package main

import (
	"fmt"
	"image"
	"image/color"
	"log"
	"os"
	"os/exec"
	"slices"
	"syscall"

	"github.com/jezek/xgb/res"
	"github.com/jezek/xgb/xproto"
)

const (
	menuPx     = 14
	hintPx     = 11
	menuPad    = 6
	menuRow    = 26
	menuSep    = 9
	menuIndent = 22
	maxWindows = 20
	escapeKey  = 9 // the same keycode on every Linux X server
)

// Command is a custom menu entry from the config.
type Command struct{ Label, Shell string }

// entry is one menu line. Without an action it is plain text, and without a label a separator.
type entry struct {
	label  string
	hint   string // shown on the right
	mark   bool
	dim    bool
	danger bool
	run    func(t uint32) // t is the X time of the click
}

type Menu struct {
	item    *Item
	prompt  *Prompt // replaces the entries when set
	entries []entry
	rect    image.Rectangle // on the screen
	hover   int
	armed   bool // the button was pressed inside the menu
}

// start runs a program in its own session, so it outlives the dock.
func start(dir string, args ...string) error {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	if dir == "" {
		cmd.Dir = home()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func (d *Dock) launch(it *Item) {
	if err := it.app.launch(); err != nil {
		log.Printf("launch %s: %v", it.name, err)
	}
}

// menuID is the name used for the item in "menu." config keys.
func (it *Item) menuID() string {
	switch {
	case it.widget != "":
		return it.widget
	case it.app != nil:
		return it.app.ID
	}
	return it.class
}

func (d *Dock) menuEntries(it *Item) (list []entry) {
	section := func(add []entry) {
		if len(list) > 0 && len(add) > 0 {
			list = append(list, entry{})
		}
		list = append(list, add...)
	}

	var wins []entry
	for _, w := range it.wins[:min(len(it.wins), maxWindows)] {
		title := d.x.title(w)
		if title == "" {
			title = it.name
		}
		wins = append(wins, entry{label: title, mark: w == d.active,
			run: func(t uint32) { d.activate(w, xproto.Timestamp(t)) }})
	}
	section(wins)

	var nets []entry
	if it.widget == "wifi" {
		var actions []entry
		actions, nets = d.wifiEntries(it)
		section(actions)
	}

	section(d.commandEntries(it))
	section(nets)

	var std []entry
	if it.app != nil {
		label := "Open"
		if len(it.wins) > 0 {
			label = "New window"
		}
		std = append(std, entry{label: label, run: func(uint32) { d.launch(it) }})
	}
	if n := len(it.wins); n > 0 {
		wins, label := slices.Clone(it.wins), "Close"
		if n > 1 {
			label = fmt.Sprintf("Close all (%d)", n)
		}
		std = append(std, entry{label: label, run: func(t uint32) {
			for _, w := range wins {
				d.x.ask(w, "_NET_CLOSE_WINDOW", t, 2)
			}
		}}, entry{label: "Force quit", danger: true, run: func(uint32) {
			for _, w := range wins {
				d.x.kill(w)
			}
		}})
	}
	section(std)
	return list
}

// commandEntries are the item's own commands from the config.
func (d *Dock) commandEntries(it *Item) (list []entry) {
	cmds := d.cfg.Menu[it.menuID()]
	if it.widget == "" && it.tray == nil {
		cmds = append(slices.Clone(cmds), d.cfg.Menu["*"]...)
	}
	for _, c := range cmds {
		list = append(list, entry{label: c.Label, run: func(uint32) {
			if err := start("", "/bin/sh", "-c", c.Shell); err != nil {
				log.Printf("menu command %q: %v", c.Label, err)
			}
		}})
	}
	return list
}

// pid asks the X server which local process owns w. Unlike _NET_WM_PID, the
// answer does not come from the client, so it cannot point at another process.
func (x *X) pid(w xproto.Window) int {
	if !x.hasRes {
		return 0
	}
	r, err := res.QueryClientIds(x.Conn, 1,
		[]res.ClientIdSpec{{Client: uint32(w), Mask: res.ClientIdMaskLocalClientPID}}).Reply()
	if err != nil {
		return 0
	}
	for _, id := range r.Ids {
		if id.Spec.Mask == res.ClientIdMaskLocalClientPID && len(id.Value) > 0 {
			return int(int32(id.Value[0]))
		}
	}
	return 0
}

// kill ends the process behind w, or cuts its X connection if the process is unknown.
func (x *X) kill(w xproto.Window) {
	if pid := x.pid(w); pid > 1 && pid != os.Getpid() {
		if err := syscall.Kill(pid, syscall.SIGKILL); err == nil || err == syscall.ESRCH {
			return
		}
	}
	xproto.KillClient(x.Conn, uint32(w))
}

func (e entry) height() int {
	if e.label == "" {
		return menuSep
	}
	return menuRow
}

func (d *Dock) indexOf(it *Item) int { return slices.Index(d.items, it) }

func (d *Dock) openMenu(i int, t xproto.Timestamp) {
	it := d.items[i]
	if it.widget == "wifi" {
		d.scanWifi()
	}
	d.showEntries(i, d.menuEntries(it), t)
}

func (d *Dock) showEntries(i int, list []entry, t xproto.Timestamp) {
	if len(list) == 0 {
		return
	}
	w, h := d.layoutMenu(list)
	d.showMenu(&Menu{item: d.items[i], entries: list, hover: -1, rect: d.beside(i, w, h)}, t)
}

// layoutMenu shortens long labels and returns the size of the menu.
func (d *Dock) layoutMenu(list []entry) (w, h int) {
	w, h = 120, 2*menuPad
	for j := range list {
		list[j].label = d.fonts.clip(list[j].label, menuPx, d.screen.Dx()/4)
		lw := d.fonts.width(list[j].label, menuPx) + menuIndent + 2*menuPad + 8
		if list[j].hint != "" {
			lw += d.fonts.width(list[j].hint, hintPx) + 16
		}
		w = max(w, lw)
		h += list[j].height()
	}
	return w, h
}

// updateMenu rebuilds the open menu. The top edge stays put if the screen has room.
func (d *Dock) updateMenu() {
	m, s := d.menu, d.screen
	list := d.menuEntries(m.item)
	w, h := d.layoutMenu(list)
	at := image.Pt(m.rect.Min.X, max(s.Min.Y, min(m.rect.Min.Y, s.Max.Y-h)))
	switch d.cfg.Position {
	case "right":
		at.X = m.rect.Max.X - w
	case "bottom":
		at.Y = max(s.Min.Y, m.rect.Max.Y-h)
	}
	at.X = max(s.Min.X, min(at.X, s.Max.X-w))
	m.entries, m.rect = list, image.Rect(at.X, at.Y, at.X+w, at.Y+h)
	m.hover, m.armed = -1, false // whatever was under the pointer may have moved
	d.move(d.menuWin, m.rect)
	d.drawMenu()
}

// showMenu puts m on the screen and takes over the pointer and the keyboard.
func (d *Dock) showMenu(m *Menu, t xproto.Timestamp) {
	d.setHover(-1)
	d.move(d.menuWin, m.rect)
	xproto.ConfigureWindow(d.x.Conn, d.menuWin, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
	xproto.MapWindow(d.x.Conn, d.menuWin)
	g, err := xproto.GrabPointer(d.x.Conn, false, d.menuWin,
		xproto.EventMaskButtonPress|xproto.EventMaskButtonRelease|xproto.EventMaskPointerMotion,
		xproto.GrabModeAsync, xproto.GrabModeAsync, 0, 0, t).Reply()
	if err != nil || g.Status != xproto.GrabStatusSuccess {
		xproto.UnmapWindow(d.x.Conn, d.menuWin)
		return
	}
	xproto.GrabKeyboard(d.x.Conn, false, d.menuWin, t, xproto.GrabModeAsync, xproto.GrabModeAsync).Reply()
	d.menu = m
	d.drawMenu()
}

func (d *Dock) closeMenu() {
	if d.menu == nil {
		return
	}
	if p := d.menu.prompt; p != nil {
		clear(p.text)
	} else if d.menu.item.widget == "wifi" {
		d.wifi.err = "" // it has been seen now
	}
	d.menu = nil
	xproto.UngrabKeyboard(d.x.Conn, 0)
	xproto.UngrabPointer(d.x.Conn, 0)
	xproto.UnmapWindow(d.x.Conn, d.menuWin)
	if d.cfg.Autohide && d.shown {
		d.hideT.Reset(d.cfg.HideDelay)
	}
}

func (d *Dock) drawMenu() {
	m := d.menu
	img := image.NewRGBA(image.Rect(0, 0, m.rect.Dx(), m.rect.Dy()))
	bg := d.cfg.Background
	bg.A = 0xf0
	roundRect(img, img.Rect, 8, bg)
	if m.prompt != nil {
		d.drawPrompt(img)
		d.x.put(d.menuWin, d.menuGC, img)
		return
	}
	y := menuPad
	for i, e := range m.entries {
		row := image.Rect(menuPad, y, img.Rect.Dx()-menuPad, y+e.height())
		y = row.Max.Y
		if e.label == "" {
			mid := row.Min.Y + menuSep/2
			roundRect(img, image.Rect(row.Min.X+4, mid, row.Max.X-4, mid+1), 0, d.cfg.Highlight)
			continue
		}
		if i == m.hover {
			roundRect(img, row, 5, d.cfg.Highlight)
		}
		cy := (row.Min.Y + row.Max.Y) / 2
		if e.mark {
			roundRect(img, image.Rect(row.Min.X+7, cy-3, row.Min.X+13, cy+3), 3, d.cfg.Accent)
		}
		col := d.cfg.Text
		if e.dim {
			col.A = 0x90
		}
		if e.danger {
			col = color.NRGBA{0xff, 0x7b, 0x72, 0xff}
		}
		d.fonts.left(img, e.label, row.Min.X+menuIndent, cy, menuPx, col)
		if e.hint != "" {
			col.A = 0x90
			d.fonts.left(img, e.hint, row.Max.X-8-d.fonts.width(e.hint, hintPx), cy, hintPx, col)
		}
	}
	d.x.put(d.menuWin, d.menuGC, img)
}

// at returns the entry under a point relative to the menu, or -1.
func (m *Menu) at(x, y int16) int {
	if int(x) < 0 || int(x) >= m.rect.Dx() {
		return -1
	}
	top := menuPad
	for i, e := range m.entries {
		if int(y) >= top && int(y) < top+e.height() {
			if e.run == nil {
				return -1
			}
			return i
		}
		top += e.height()
	}
	return -1
}

// menuEvent handles input while the menu holds the pointer; it reports whether ev was used.
func (d *Dock) menuEvent(ev any) bool {
	m := d.menu
	if m == nil {
		return false
	}
	switch e := ev.(type) {
	case xproto.MotionNotifyEvent:
		if e.Event != d.menuWin {
			return true
		}
		if i := m.at(e.EventX, e.EventY); i != m.hover {
			m.hover = i
			d.drawMenu()
		}
	case xproto.ButtonPressEvent:
		p := image.Pt(int(e.EventX), int(e.EventY))
		m.armed = p.In(image.Rect(0, 0, m.rect.Dx(), m.rect.Dy()))
		if !m.armed {
			d.closeMenu()
		}
	case xproto.ButtonReleaseEvent:
		if i := m.at(e.EventX, e.EventY); m.armed && i >= 0 && e.Detail == 1 {
			run := m.entries[i].run
			d.closeMenu()
			run(uint32(e.Time))
		}
	case xproto.KeyPressEvent:
		if e.Detail == escapeKey {
			d.closeMenu()
		} else if m.prompt != nil {
			d.promptKey(e)
		}
	case xproto.SelectionNotifyEvent:
		d.paste()
	case xproto.EnterNotifyEvent, xproto.LeaveNotifyEvent:
	case xproto.ExposeEvent:
		if e.Window != d.menuWin {
			return false
		}
		d.drawMenu()
	default:
		return false
	}
	return true
}
