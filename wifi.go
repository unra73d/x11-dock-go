package main

import (
	"cmp"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Paths are variables so that tests can replace them.
var (
	sysClass  = "/sys/class"
	rfkillDev = "/dev/rfkill"
	wpaDir    = "/run/wpa_supplicant"
)

type security int

const (
	secOpen security = iota
	secPSK
	secSAE     // WPA3 only
	secPSKSAE  // WPA2 and WPA3
	secUnknown // enterprise, WEP: only usable when already configured
)

type network struct {
	ssid    string // raw bytes, not always valid UTF-8
	id      string // the backend's name for a saved network
	known   bool
	current bool
	sec     security
	signal  int
}

func (n network) label() string { return printable(n.ssid) }

func (n network) needsPassword() bool {
	return !n.known && (n.sec == secPSK || n.sec == secSAE || n.sec == secPSKSAE)
}

// printable makes a name from the air safe to draw.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

var (
	errPassword = errors.New("wrong password")
	errTimeout  = errors.New("no answer from the network")
	errNotSaved = errors.New("connected, but the network could not be saved")
	errNoWifi   = errors.New("no NetworkManager or wpa_supplicant socket")
)

// wifiBackend is a service that manages Wi-Fi. Calls block, so they run outside the main loop.
type wifiBackend interface {
	current() (ssid string)
	scan() ([]network, error)
	connect(n network, password string) error
	disconnect() error
	radio(on bool) error
}

// wifiIface returns the first wireless interface.
func wifiIface() string {
	dirs, _ := filepath.Glob(filepath.Join(sysClass, "net", "*", "phy80211"))
	if len(dirs) == 0 {
		return ""
	}
	return filepath.Base(filepath.Dir(dirs[0]))
}

func findWifi() wifiBackend {
	iface := wifiIface()
	if iface == "" {
		return nil
	}
	if nm := (nmcli{iface}); nm.running() {
		return nm
	}
	if p := filepath.Join(wpaDir, iface); exists(p) {
		return wpa{p}
	}
	return nil
}

// --- radio switch ---

func readTrim(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }

type radioState struct{ present, on, hard bool }

func readRadio() (r radioState) {
	dirs, _ := filepath.Glob(filepath.Join(sysClass, "rfkill", "rfkill*"))
	for _, d := range dirs {
		if readTrim(d+"/type") != "wlan" {
			continue
		}
		r.present = true
		if readTrim(d+"/hard") == "1" {
			r.hard = true
		} else if readTrim(d+"/soft") == "0" {
			r.on = true
		}
	}
	if !r.present { // no switch: the radio is always on
		r.on = wifiIface() != ""
	}
	return r
}

// setRadio blocks or unblocks every Wi-Fi adapter, and no other kind of radio.
func setRadio(on bool) error {
	f, err := os.OpenFile(rfkillDev, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	const typeWLAN, opChangeAll = 1, 3
	ev := []byte{0, 0, 0, 0, typeWLAN, opChangeAll, 1, 0} // struct rfkill_event
	if on {
		ev[6] = 0
	}
	_, err = f.Write(ev)
	return err
}

func wifiConnected() bool {
	i := wifiIface()
	return i != "" && readTrim(filepath.Join(sysClass, "net", i, "operstate")) == "up"
}

// tidy keeps the strongest entry for each name, with the current network first.
func tidy(list []network) (out []network) {
	slices.SortStableFunc(list, func(a, b network) int { return cmp.Compare(b.signal, a.signal) })
	seen := map[string]bool{}
	for _, n := range list {
		if n.ssid != "" && !seen[n.ssid] && strings.Trim(n.ssid, "\x00") != "" {
			seen[n.ssid] = true
			out = append(out, n)
		}
	}
	rank := func(n network) int {
		switch {
		case n.current:
			return 0
		case n.known:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b network) int { return rank(a) - rank(b) })
	return out[:min(len(out), 15)]
}

// --- NetworkManager ---

type nmcli struct{ iface string }

func (nmcli) cmd(args ...string) *exec.Cmd {
	c := exec.Command("nmcli", args...)
	c.Env = append(os.Environ(), "LC_ALL=C")
	return c
}

func (m nmcli) run(args ...string) (string, error) {
	return nmResult(m.cmd(args...).CombinedOutput())
}

func nmResult(b []byte, err error) (string, error) {
	out := strings.TrimSpace(string(b))
	if err != nil {
		if strings.Contains(out, "Secrets were required") || strings.Contains(out, "property is invalid") {
			return out, errPassword
		}
		if out != "" {
			return out, errors.New(printable(out[strings.LastIndexByte(out, '\n')+1:]))
		}
	}
	return out, err
}

func (m nmcli) running() bool {
	if _, err := exec.LookPath("nmcli"); err != nil {
		return false
	}
	out, err := m.run("-t", "-f", "RUNNING", "general")
	return err == nil && out == "running"
}

// nmFields splits a line of "nmcli -t" output, where : and \ are escaped.
func nmFields(line string) []string {
	f := []string{""}
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line):
			i++
			f[len(f)-1] += string(line[i : i+1])
		case line[i] == ':':
			f = append(f, "")
		default:
			f[len(f)-1] += line[i : i+1]
		}
	}
	return f
}

func (m nmcli) list(rescan string) ([]network, error) {
	saved := map[string]string{}
	out, _ := m.run("-t", "-f", "UUID,TYPE", "connection", "show")
	for _, l := range strings.Split(out, "\n") {
		if f := nmFields(l); len(f) == 2 && f[1] == "802-11-wireless" {
			if ssid, err := m.run("-g", "802-11-wireless.ssid", "connection", "show", "uuid", f[0]); err == nil {
				saved[nmFields(ssid)[0]] = f[0]
			}
		}
	}
	out, err := m.run("-t", "-f", "IN-USE,SIGNAL,SECURITY,SSID", "device", "wifi", "list",
		"ifname", m.iface, "--rescan", rescan)
	if err != nil {
		return nil, err
	}
	var list []network
	for _, l := range strings.Split(out, "\n") {
		f := nmFields(l)
		if len(f) != 4 {
			continue
		}
		n := network{ssid: f[3], current: f[0] == "*"}
		n.signal, _ = strconv.Atoi(f[1])
		n.id, n.known = saved[n.ssid]
		switch s := f[2]; {
		case s == "" || s == "--" || strings.HasPrefix(s, "OWE"):
		case strings.Contains(s, "802.1X") || strings.Contains(s, "WEP"):
			n.sec = secUnknown
		default:
			n.sec = secPSK
		}
		list = append(list, n)
	}
	return tidy(list), nil
}

func (m nmcli) scan() ([]network, error) { return m.list("yes") }

func (m nmcli) current() string {
	list, _ := m.list("no")
	if len(list) > 0 && list[0].current {
		return list[0].ssid
	}
	return ""
}

func (m nmcli) connect(n network, password string) error {
	if n.known {
		_, err := m.run("connection", "up", "uuid", n.id, "ifname", m.iface)
		return err
	}
	// The password goes through stdin: arguments are visible to every user.
	c := m.cmd("--ask", "device", "wifi", "connect", n.ssid, "ifname", m.iface)
	c.Stdin = strings.NewReader(password + "\n")
	_, err := nmResult(c.CombinedOutput())
	return err
}

func (m nmcli) disconnect() error { _, err := m.run("device", "disconnect", m.iface); return err }

func (m nmcli) radio(on bool) error {
	_, err := m.run("radio", "wifi", map[bool]string{true: "on", false: "off"}[on])
	return err
}

// --- widget ---

// wifiState is what the main loop knows; only the main loop touches it.
type wifiState struct {
	ssid     string
	nets     []network
	scanning bool
	busy     string // name of the network being joined
	err      string
}

// background runs work outside the main loop, then done inside it.
func (d *Dock) background(work func() (done func())) {
	go func() { d.posts <- work() }()
}

func (d *Dock) hasWidget(name string) bool {
	return slices.ContainsFunc(d.items, func(it *Item) bool { return it.widget == name })
}

func (d *Dock) refreshWifi() {
	if !d.hasWidget("wifi") {
		return
	}
	d.background(func() func() {
		ssid := ""
		if b := findWifi(); b != nil && wifiConnected() {
			ssid = b.current()
		}
		return func() { d.wifi.ssid = ssid; d.wifiChanged() }
	})
}

// wifiChanged repaints the icon, and the Wi-Fi menu if it is open.
func (d *Dock) wifiChanged() {
	d.redraw()
	if d.menu != nil && d.menu.prompt == nil && d.menu.item.widget == "wifi" {
		d.updateMenu()
	}
}

func (d *Dock) scanWifi() {
	if d.wifi.scanning || !readRadio().on {
		return
	}
	d.wifi.scanning = true
	d.background(func() func() {
		b, err := findWifi(), errNoWifi
		var nets []network
		if b != nil {
			nets, err = b.scan()
		}
		return func() {
			d.wifi.scanning = false
			if err != nil {
				d.wifi.err = err.Error()
			} else {
				d.wifi.nets, d.wifi.ssid = nets, ""
				if len(nets) > 0 && nets[0].current {
					d.wifi.ssid = nets[0].ssid
				}
			}
			d.wifiChanged()
		}
	})
}

// wifiDo runs an action, shows its error and refreshes the state.
func (d *Dock) wifiDo(action func(b wifiBackend) error) {
	d.wifi.err = ""
	d.redraw()
	d.background(func() func() {
		err := action(findWifi())
		return func() {
			d.wifi.busy = ""
			if err != nil {
				d.wifi.err = err.Error()
			}
			d.wifi.nets = nil
			d.refreshWifi()
		}
	})
}

func (d *Dock) joinWifi(n network, password string) {
	d.wifi.busy = n.ssid
	d.wifiDo(func(b wifiBackend) error {
		if b == nil {
			return errNoWifi
		}
		return b.connect(n, password)
	})
}

func (d *Dock) switchRadio(on bool) {
	d.wifiDo(func(b wifiBackend) error {
		var err error
		if b != nil {
			err = b.radio(on)
		} else {
			err = setRadio(on)
		}
		if err == nil && on {
			time.Sleep(2 * time.Second) // let the adapter start before asking for its state
		}
		return err
	})
}

func (d *Dock) wifiEntries(it *Item) (actions, nets []entry) {
	st, radio := &d.wifi, readRadio()
	if st.err != "" {
		actions = append(actions, entry{label: st.err, danger: true})
	}
	if st.busy != "" {
		actions = append(actions, entry{label: "Connecting to " + printable(st.busy) + "…", dim: true})
	}
	if radio.on && wifiConnected() {
		label := "Disconnect"
		if st.ssid != "" {
			label += " from " + printable(st.ssid)
		}
		actions = append(actions, entry{label: label, run: func(uint32) {
			d.wifiDo(func(b wifiBackend) error {
				if b == nil {
					return errNoWifi
				}
				return b.disconnect()
			})
		}})
	}
	switch {
	case radio.hard:
		actions = append(actions, entry{label: "Blocked by a hardware switch", dim: true})
	case radio.on:
		actions = append(actions, entry{label: "Turn Wi-Fi off", run: func(uint32) { d.switchRadio(false) }})
	default:
		actions = append(actions, entry{label: "Turn Wi-Fi on", run: func(uint32) { d.switchRadio(true) }})
	}
	if !radio.on {
		return actions, nil
	}
	for _, n := range st.nets {
		e := entry{label: n.label(), mark: n.current}
		switch {
		case n.current:
		case n.known:
			e.hint = "saved"
		case n.sec == secOpen:
			e.hint = "open"
		case n.sec == secUnknown:
			e.hint, e.dim = "not supported", true
		}
		if !n.current && !e.dim && st.busy == "" {
			e.run = func(t uint32) {
				if n.needsPassword() {
					d.openPrompt(it, n, t)
				} else {
					d.joinWifi(n, "")
				}
			}
		}
		nets = append(nets, e)
	}
	if st.scanning {
		nets = append(nets, entry{label: "Scanning…", dim: true})
	} else if len(nets) == 0 && st.err == "" {
		nets = append(nets, entry{label: "No networks found", dim: true})
	}
	return actions, nets
}
