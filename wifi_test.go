package main

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestUnescape(t *testing.T) {
	for in, want := range map[string]string{
		`plain`: "plain", `a\\b\"c`: `a\b"c`, `\xd0\x9a`: "К", `\x0`: `\x0`, `end\`: `end\`, `\n\t\e`: "\n\t\x1b",
	} {
		if got := unescape(in); got != want {
			t.Errorf("unescape(%q) = %q, want %q", in, got, want)
		}
	}
	if got := printable("a\x1b\xffb"); got != "a??b" {
		t.Errorf("printable = %q", got)
	}
}

const scanReply = "bssid / frequency / signal level / flags / ssid\n" +
	"02:00:00:00:00:01\t2412\t-80\t[WPA2-PSK-CCMP][ESS]\tHome\n" +
	"02:00:00:00:00:02\t5180\t-40\t[WPA2-PSK-CCMP][ESS]\tHome\n" +
	"02:00:00:00:00:03\t2437\t-50\t[WPA2-PSK+SAE-CCMP][ESS]\tNew\n" +
	"02:00:00:00:00:04\t2437\t-30\t[ESS]\tCafe\n" +
	"02:00:00:00:00:05\t2437\t-60\t[WPA2-EAP-CCMP][ESS]\tOffice\n" +
	"02:00:00:00:00:06\t2437\t-20\t[WPA2-SAE-CCMP][ESS]\t\n"

func TestParseScan(t *testing.T) {
	got := parseScan(scanReply, []savedNet{{"0", "Home", true, false}})
	want := []network{
		{"Home", "0", true, true, secPSK, -40},
		{"Cafe", "", false, false, secOpen, -30},
		{"New", "", false, false, secPSKSAE, -50},
		{"Office", "", false, false, secUnknown, -60},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// fakeWpa answers like wpa_supplicant and records the commands it gets.
func fakeWpa(t *testing.T, answer func(cmd string) []string) (wpa, func() []string) {
	p := filepath.Join(t.TempDir(), "sock")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: p, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	var mu sync.Mutex
	var log []string
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := c.ReadFromUnix(buf)
			if err != nil {
				return
			}
			cmd := string(buf[:n])
			mu.Lock()
			log = append(log, cmd)
			mu.Unlock()
			for _, a := range answer(cmd) {
				c.WriteToUnix([]byte(a), from)
			}
		}
	}()
	return wpa{p}, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(log) }
}

func wpaAnswers(result string) func(string) []string {
	return func(cmd string) []string {
		switch {
		case cmd == "LIST_NETWORKS":
			return []string{"network id / ssid / bssid / flags\n0\tHome\tany\t[CURRENT]\n1\tOld\tany\t[DISABLED]\n"}
		case cmd == "ADD_NETWORK":
			return []string{"2\n"}
		case cmd == "SCAN":
			return []string{"<3>CTRL-EVENT-SCAN-STARTED ", "OK\n", "<3>CTRL-EVENT-SCAN-RESULTS "}
		case cmd == "SCAN_RESULTS":
			return []string{scanReply}
		case strings.HasPrefix(cmd, "SELECT_NETWORK"):
			return []string{"OK\n", "<3>CTRL-EVENT-CONNECTED - Connection to 02:00:00:00:00:02 completed [id=0 id_str=]", result}
		}
		return []string{"OK\n"}
	}
}

func TestWpaJoin(t *testing.T) {
	n := network{ssid: "New", sec: secPSKSAE}
	w, log := fakeWpa(t, wpaAnswers("<3>CTRL-EVENT-CONNECTED - Connection to 02:00:00:00:00:03 completed [id=2 id_str=]"))
	if err := w.connect(n, `pa"ss word`); err != nil {
		t.Fatal(err)
	}
	want := []string{"LIST_NETWORKS", "ADD_NETWORK", "SET_NETWORK 2 ssid 4e6577", `SET_NETWORK 2 psk "pa"ss word"`,
		"SET_NETWORK 2 key_mgmt WPA-PSK SAE", "SET_NETWORK 2 ieee80211w 1", "ATTACH", "SELECT_NETWORK 2", "DETACH",
		"ENABLE_NETWORK 0", "SAVE_CONFIG"}
	if got := log(); !slices.Equal(got, want) {
		t.Errorf("commands:\n%q\nwant\n%q", got, want)
	}
}

func TestWpaWrongPassword(t *testing.T) {
	w, log := fakeWpa(t, wpaAnswers(`<3>CTRL-EVENT-SSID-TEMP-DISABLED id=2 ssid="New" auth_failures=1 duration=10 reason=WRONG_KEY`))
	if err := w.connect(network{ssid: "New", sec: secPSK}, "12345678"); err != errPassword {
		t.Fatalf("err = %v", err)
	}
	got := log()
	if tail := got[len(got)-2:]; !slices.Equal(tail, []string{"REMOVE_NETWORK 2", "ENABLE_NETWORK 0"}) {
		t.Errorf("the failed network was not undone: %q", got)
	}
}

func TestWpaScan(t *testing.T) {
	w, _ := fakeWpa(t, wpaAnswers(""))
	nets, err := w.scan()
	if err != nil || len(nets) != 4 || !nets[0].current {
		t.Errorf("scan = %+v, %v", nets, err)
	}
	if s := w.current(); s != "Home" {
		t.Errorf("current = %q", s)
	}
}

// TestRealWpa checks the commands against a real wpa_supplicant, if WPA_TEST_SOCKET names one.
func TestRealWpa(t *testing.T) {
	p := os.Getenv("WPA_TEST_SOCKET")
	if p == "" {
		t.Skip("WPA_TEST_SOCKET is not set")
	}
	c, err := wpa{p}.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, sec := range []security{secOpen, secPSK, secSAE, secPSKSAE} {
		name := "Мережа \"1\"\n"
		id, err := c.add(network{ssid: name, sec: sec}, `p"a\ss w#rd`)
		if err != nil {
			t.Fatalf("security %d: %v", sec, err)
		}
		saved, _ := c.saved()
		if last := saved[len(saved)-1]; last.id != id || last.ssid != name {
			t.Errorf("saved as %+v", last)
		}
		if err := c.do("SAVE_CONFIG"); err != nil {
			t.Error(err)
		}
		if err := c.do("REMOVE_NETWORK " + id); err != nil {
			t.Error(err)
		}
	}
	if err := c.do("SAVE_CONFIG"); err != nil {
		t.Error(err)
	}
}

func TestRadio(t *testing.T) {
	dir := t.TempDir()
	defer func(a, b string) { sysClass, rfkillDev = a, b }(sysClass, rfkillDev)
	sysClass, rfkillDev = dir, filepath.Join(dir, "dev")
	put := func(p, s string) {
		p = filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o644)
	}
	put("rfkill/rfkill0/type", "bluetooth\n")
	put("rfkill/rfkill0/soft", "0\n")
	put("rfkill/rfkill1/type", "wlan\n")
	put("rfkill/rfkill1/soft", "1\n")
	put("rfkill/rfkill1/hard", "0\n")
	if r := readRadio(); r != (radioState{present: true}) {
		t.Errorf("blocked radio = %+v", r)
	}
	put("rfkill/rfkill1/soft", "0\n")
	if r := readRadio(); !r.on {
		t.Errorf("open radio = %+v", r)
	}
	for on, want := range map[bool]string{false: "\x00\x00\x00\x00\x01\x03\x01\x00", true: "\x00\x00\x00\x00\x01\x03\x00\x00"} {
		put("dev", "")
		if err := setRadio(on); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(rfkillDev); string(b) != want {
			t.Errorf("setRadio(%v) wrote %q", on, b)
		}
	}
}

func TestNmcli(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/log"
case "$*" in
*RUNNING*) echo running;;
*UUID,TYPE*) printf 'u-1:802-11-wireless\nu-2:802-3-ethernet\n';;
*802-11-wireless.ssid*) echo 'Ho\:me';;
*"wifi list"*) printf '*:80:WPA2:Ho\\:me\n :90:WPA1 WPA2:New\n :70::Cafe\n :60:WPA2 802.1X:Office\n';;
*--ask*) read p; echo "stdin=$p" >> "` + dir + `/log"; [ "$p" = goodpass ] || { echo 'Error: Connection activation failed: (7) Secrets were required, but not provided.'; exit 4; };;
esac
`
	os.WriteFile(filepath.Join(dir, "nmcli"), []byte(script), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	m := nmcli{"wlan0"}
	if !m.running() {
		t.Fatal("not running")
	}
	nets, err := m.scan()
	want := []network{{"Ho:me", "u-1", true, true, secPSK, 80}, {"New", "", false, false, secPSK, 90},
		{"Cafe", "", false, false, secOpen, 70}, {"Office", "", false, false, secUnknown, 60}}
	if err != nil || !slices.Equal(nets, want) {
		t.Errorf("scan = %+v, %v", nets, err)
	}
	if err := m.connect(nets[1], "goodpass"); err != nil {
		t.Error(err)
	}
	if err := m.connect(nets[1], "badpass1"); err != errPassword {
		t.Errorf("wrong password: %v", err)
	}
	if err := m.connect(nets[0], ""); err != nil {
		t.Error(err)
	}
	log, _ := os.ReadFile(dir + "/log")
	for _, l := range strings.Split(string(log), "\n") {
		if strings.Contains(l, "goodpass") && !strings.HasPrefix(l, "stdin=") {
			t.Errorf("the password is visible in arguments: %q", l)
		}
	}
	if !strings.Contains(string(log), "connection up uuid u-1 ifname wlan0") {
		t.Errorf("saved network was not brought up:\n%s", log)
	}
}
