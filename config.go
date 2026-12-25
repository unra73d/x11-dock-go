package main

import (
	"bufio"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Position   string // left, right, top, bottom
	IconSize   int
	Autohide   bool
	Fill       bool // panel spans the whole edge
	ShowDelay  time.Duration
	HideDelay  time.Duration
	Animation  time.Duration
	Tooltips   bool
	Tray       bool // small widgets and tray icons at the end of the dock
	IconTheme  string
	Font       string
	Background color.NRGBA
	Highlight  color.NRGBA
	Accent     color.NRGBA
	Text       color.NRGBA
	Items      []string
	Icons      map[string]string    // item id -> icon name or path
	Menu       map[string][]Command // item id, or * for every app
}

func home() string { h, _ := os.UserHomeDir(); return h }

func configDir() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "fridock")
	}
	return filepath.Join(home(), ".config", "fridock")
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

// parseColor accepts #rrggbb and #rrggbbaa.
func parseColor(s string) (c color.NRGBA, err error) {
	h := strings.TrimPrefix(s, "#")
	if len(h) == 6 {
		h += "ff"
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil || len(h) != 8 {
		return c, fmt.Errorf("bad color %q", s)
	}
	return color.NRGBA{uint8(v >> 24), uint8(v >> 16), uint8(v >> 8), uint8(v)}, nil
}

func loadConfig(path string) (*Config, error) {
	c := &Config{
		Position: "left", IconSize: 48, Autohide: true, Fill: true,
		ShowDelay: 50 * time.Millisecond, HideDelay: 600 * time.Millisecond,
		Animation: 120 * time.Millisecond, Tooltips: true, Tray: true, IconTheme: "hicolor",
		Background: color.NRGBA{0x18, 0x1a, 0x20, 0xb0},
		Highlight:  color.NRGBA{0xff, 0xff, 0xff, 0x30},
		Accent:     color.NRGBA{0x8f, 0xc7, 0xff, 0xff},
		Text:       color.NRGBA{0xee, 0xee, 0xee, 0xff},
		Icons:      map[string]string{},
		Menu:       map[string][]Command{},
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected key = value", path, n)
		}
		if err := c.set(strings.TrimSpace(k), strings.TrimSpace(v)); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
	}
	return c, sc.Err()
}

func (c *Config) set(k, v string) (err error) {
	ms := func(d *time.Duration) error {
		n, err := strconv.Atoi(v)
		if err == nil && n < 0 {
			err = fmt.Errorf("%s must not be negative", k)
		}
		*d = time.Duration(n) * time.Millisecond
		return err
	}
	switch k {
	case "position":
		switch v {
		case "left", "right", "top", "bottom":
			c.Position = v
		default:
			err = fmt.Errorf("bad position %q", v)
		}
	case "icon_size":
		c.IconSize, err = strconv.Atoi(v)
		if err == nil && (c.IconSize < 16 || c.IconSize > 256) {
			err = fmt.Errorf("icon_size must be 16..256")
		}
	case "autohide":
		c.Autohide, err = strconv.ParseBool(v)
	case "fill":
		c.Fill, err = strconv.ParseBool(v)
	case "tooltips":
		c.Tooltips, err = strconv.ParseBool(v)
	case "tray":
		c.Tray, err = strconv.ParseBool(v)
	case "show_delay":
		err = ms(&c.ShowDelay)
	case "hide_delay":
		err = ms(&c.HideDelay)
	case "animation":
		err = ms(&c.Animation)
	case "icon_theme":
		c.IconTheme = v
	case "font":
		c.Font = expand(v)
	case "background":
		c.Background, err = parseColor(v)
	case "highlight":
		c.Highlight, err = parseColor(v)
	case "accent":
		c.Accent, err = parseColor(v)
	case "text":
		c.Text, err = parseColor(v)
	case "item":
		c.Items = append(c.Items, v)
	default:
		if id, ok := strings.CutPrefix(k, "menu."); ok {
			label, cmd, _ := strings.Cut(v, "|")
			label, cmd = strings.TrimSpace(label), strings.TrimSpace(cmd)
			if label == "" || cmd == "" {
				return fmt.Errorf("expected %s = Label | command", k)
			}
			c.Menu[id] = append(c.Menu[id], Command{label, cmd})
			return nil
		}
		id, ok := strings.CutPrefix(k, "icon.")
		if !ok {
			return fmt.Errorf("unknown key %q", k)
		}
		c.Icons[id] = expand(v)
	}
	return err
}
