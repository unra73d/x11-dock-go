package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// wpa talks to the control socket of wpa_supplicant.
type wpa struct{ path string }

type wpaConn struct{ *net.UnixConn }

var wpaSerial atomic.Uint32

func (w wpa) dial() (wpaConn, error) {
	// An abstract address needs no file. The socket is connected, so the
	// kernel drops datagrams from anyone but wpa_supplicant.
	local := fmt.Sprintf("@fridock-%d-%d", os.Getpid(), wpaSerial.Add(1))
	c, err := net.DialUnix("unixgram", &net.UnixAddr{Name: local, Net: "unixgram"},
		&net.UnixAddr{Name: w.path, Net: "unixgram"})
	if errors.Is(err, os.ErrPermission) {
		err = errors.New("no permission to control wpa_supplicant")
	}
	return wpaConn{c}, err
}

func (c wpaConn) read(until time.Time) (string, error) {
	buf := make([]byte, 8192)
	c.SetReadDeadline(until)
	n, err := c.Read(buf)
	return string(buf[:n]), err
}

func (c wpaConn) ask(cmd string) (string, error) {
	if _, err := c.Write([]byte(cmd)); err != nil {
		return "", err
	}
	until := time.Now().Add(3 * time.Second)
	for {
		s, err := c.read(until)
		if err != nil {
			return "", errors.New("wpa_supplicant does not answer")
		}
		if !strings.HasPrefix(s, "<") { // skip events
			return strings.TrimSuffix(s, "\n"), nil
		}
	}
}

// do sends a command whose only good answer is OK. Errors never include arguments.
func (c wpaConn) do(cmd string) error {
	r, err := c.ask(cmd)
	if err == nil && r != "OK" {
		name, _, _ := strings.Cut(cmd, " ")
		err = fmt.Errorf("wpa_supplicant refused %s", name)
	}
	return err
}

// wait passes events to f until it is done or the time is up.
func (c wpaConn) wait(d time.Duration, f func(event string) (done bool, err error)) error {
	until := time.Now().Add(d)
	for {
		s, err := c.read(until)
		if err != nil {
			return errTimeout
		}
		if i := strings.IndexByte(s, '>'); strings.HasPrefix(s, "<") && i > 0 {
			if done, err := f(s[i+1:]); done || err != nil {
				return err
			}
		}
	}
}

// unescape reverses the printf-style escaping of names in replies.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'e':
			b.WriteByte(27)
		case 'x':
			if i+2 < len(s) {
				if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
					continue
				}
			}
			b.WriteString(`\x`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

type savedNet struct {
	id, ssid          string
	current, disabled bool
}

func (c wpaConn) saved() (list []savedNet, err error) {
	r, err := c.ask("LIST_NETWORKS")
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(r, "\n")[1:] {
		if f := strings.Split(l, "\t"); len(f) >= 4 {
			list = append(list, savedNet{f[0], unescape(f[1]),
				strings.Contains(f[3], "[CURRENT]"), strings.Contains(f[3], "[DISABLED]")})
		}
	}
	return list, nil
}

func wpaSecurity(flags string) security {
	has := func(s string) bool { return strings.Contains(flags, s) }
	switch {
	case has("PSK") && has("SAE"):
		return secPSKSAE
	case has("PSK"):
		return secPSK
	case has("SAE"):
		return secSAE
	case has("EAP") || has("WEP") || has("OWE") || has("WPA") || has("RSN"):
		return secUnknown
	}
	return secOpen
}

func parseScan(reply string, saved []savedNet) (list []network) {
	for _, l := range strings.Split(reply, "\n") {
		f := strings.SplitN(l, "\t", 5) // bssid, frequency, signal, flags, ssid
		if len(f) != 5 {
			continue
		}
		n := network{ssid: unescape(f[4]), sec: wpaSecurity(f[3])}
		n.signal, _ = strconv.Atoi(f[2])
		for _, s := range saved {
			if s.ssid == n.ssid {
				n.id, n.known, n.current = s.id, true, s.current || n.current
			}
		}
		list = append(list, n)
	}
	return tidy(list)
}

func (w wpa) scan() ([]network, error) {
	c, err := w.dial()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := c.do("ATTACH"); err != nil {
		return nil, err
	}
	// A refused scan means that one is already running, so wait either way.
	if _, err := c.ask("SCAN"); err != nil {
		return nil, err
	}
	c.wait(8*time.Second, func(ev string) (bool, error) {
		return strings.HasPrefix(ev, "CTRL-EVENT-SCAN-RESULTS") || strings.HasPrefix(ev, "CTRL-EVENT-SCAN-FAILED"), nil
	})
	c.do("DETACH")
	r, err := c.ask("SCAN_RESULTS")
	if err != nil {
		return nil, err
	}
	saved, err := c.saved()
	return parseScan(r, saved), err
}

func (w wpa) current() string {
	c, err := w.dial()
	if err != nil {
		return ""
	}
	defer c.Close()
	list, _ := c.saved()
	for _, s := range list {
		if s.current {
			return s.ssid
		}
	}
	return ""
}

func (w wpa) disconnect() error { return w.simple("DISCONNECT") }

func (w wpa) simple(cmd string) error {
	c, err := w.dial()
	if err != nil {
		return err
	}
	defer c.Close()
	return c.do(cmd)
}

func (w wpa) radio(on bool) error {
	err := setRadio(on)
	if err == nil && on {
		w.simple("RECONNECT") // in case the user had disconnected before
	}
	return err
}

func (w wpa) connect(n network, password string) error {
	c, err := w.dial()
	if err != nil {
		return err
	}
	defer c.Close()
	saved, err := c.saved()
	if err != nil {
		return err
	}
	id := n.id
	if !n.known {
		if id, err = c.add(n, password); err != nil {
			return err
		}
	}
	if err = c.do("ATTACH"); err == nil {
		if err = c.do("SELECT_NETWORK " + id); err == nil {
			err = c.wait(25*time.Second, func(ev string) (bool, error) {
				switch {
				case strings.HasPrefix(ev, "CTRL-EVENT-CONNECTED") && strings.Contains(ev, "[id="+id+" "):
					return true, nil
				case strings.HasPrefix(ev, "CTRL-EVENT-SSID-TEMP-DISABLED id="+id+" ") && strings.Contains(ev, "reason=WRONG_KEY"):
					return true, errPassword
				}
				return false, nil
			})
		}
		c.do("DETACH")
	}
	if err != nil && !n.known {
		c.do("REMOVE_NETWORK " + id)
	}
	// SELECT_NETWORK disables every other network; undo that.
	for _, s := range saved {
		if s.id != id && !s.disabled {
			c.do("ENABLE_NETWORK " + s.id)
		}
	}
	if err == nil && !n.known && c.do("SAVE_CONFIG") != nil {
		return errNotSaved
	}
	return err
}

// add creates a network entry and returns its id.
func (c wpaConn) add(n network, password string) (string, error) {
	id, err := c.ask("ADD_NETWORK")
	if err != nil {
		return "", err
	}
	if _, err := strconv.Atoi(id); err != nil {
		return "", errors.New("wpa_supplicant refused ADD_NETWORK")
	}
	// The name is sent as hex, so its bytes cannot be read as anything else.
	set := [][2]string{{"ssid", hex.EncodeToString([]byte(n.ssid))}}
	psk := [2]string{"psk", `"` + password + `"`}
	switch n.sec {
	case secOpen:
		set = append(set, [2]string{"key_mgmt", "NONE"})
	case secPSK:
		set = append(set, psk, [2]string{"key_mgmt", "WPA-PSK"})
	case secSAE:
		set = append(set, [2]string{"sae_password", psk[1]}, [2]string{"key_mgmt", "SAE"}, [2]string{"ieee80211w", "2"})
	case secPSKSAE:
		set = append(set, psk, [2]string{"key_mgmt", "WPA-PSK SAE"}, [2]string{"ieee80211w", "1"})
	}
	for _, kv := range set {
		if err := c.do("SET_NETWORK " + id + " " + kv[0] + " " + kv[1]); err != nil {
			c.do("REMOVE_NETWORK " + id)
			return "", err
		}
	}
	return id, nil
}
