package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/res"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/image/draw"
)

// Item is one slot: an app, a widget (clock, battery, keyboard, wifi, volume), or a tray icon.
type Item struct {
	widget string
	app    *App
	tray   *trayIcon
	name   string
	icon   *image.RGBA
	pinned bool
	class  string // for unpinned apps with no .desktop file
	wins   []xproto.Window
	urgent bool
}

type client struct {
	instance, class string
	skip, urgent    bool
}

type Dock struct {
	x    *X
	xkb  *Xkb
	cfg  *Config
	path string

	win, edge, tip, menuWin xproto.Window
	gc, tipGC, menuGC       xproto.Gcontext
	screen                  image.Rectangle
	w, h                    int
	fonts, thin             *Fonts // bold and regular

	items   []*Item
	clients map[xproto.Window]*client
	order   []xproto.Window
	stack   []xproto.Window
	active  xproto.Window

	shown bool
	hover int
	group int
	menu  *Menu // nil when closed

	wifi     wifiState
	wifiSeen wifiLook
	volume   volumeState
	tray     *Tray // nil when it is off or not ready
	trayBusy bool
	posts    chan func() // results of background work

	showT, hideT, tickT, wifiT, volumeT *time.Timer
}

func newTimer() *time.Timer { t := time.NewTimer(time.Hour); t.Stop(); return t }

func newDock(cfg *Config, path string) (*Dock, error) {
	xgb.Logger.SetOutput(io.Discard)
	c, err := xgb.NewConn()
	if err != nil {
		return nil, err
	}
	scr := xproto.Setup(c).DefaultScreen(c)
	d := &Dock{x: &X{Conn: c, root: scr.Root, atoms: map[string]xproto.Atom{}}, cfg: cfg, path: path, hover: -1,
		clients: map[xproto.Window]*client{}, showT: newTimer(), hideT: newTimer(), tickT: newTimer(), wifiT: newTimer(),
		volumeT: newTimer(), posts: make(chan func())}

	// Extensions register their events in a shared map, so set them up before selecting any.
	hasRandr := randr.Init(c) == nil
	if res.Init(c) == nil {
		v, err := res.QueryVersion(c, 1, 2).Reply()
		d.x.hasRes = err == nil && (v.ServerMajor > 1 || v.ServerMinor >= 2)
	}
	if d.xkb, err = newXkb(c); err != nil {
		log.Print("keyboard widget disabled: ", err)
	}
	if hasRandr {
		randr.SelectInput(c, scr.Root, randr.NotifyMaskScreenChange)
	}
	xproto.ChangeWindowAttributes(c, scr.Root, xproto.CwEventMask,
		[]uint32{xproto.EventMaskPropertyChange | xproto.EventMaskStructureNotify})

	var visual xproto.Visualid
	for _, dep := range scr.AllowedDepths {
		for _, v := range dep.Visuals {
			if dep.Depth == 32 && v.Class == xproto.VisualClassTrueColor && visual == 0 {
				visual = v.VisualId
			}
		}
	}
	if visual == 0 {
		return nil, errors.New("the X server has no 32-bit visual")
	}
	cmap, _ := xproto.NewColormapId(c)
	xproto.CreateColormap(c, xproto.ColormapAllocNone, cmap, scr.Root, visual)
	argb := func(override, mask uint32) (xproto.Window, xproto.Gcontext) {
		w, _ := xproto.NewWindowId(c)
		xproto.CreateWindow(c, 32, w, scr.Root, 0, 0, 1, 1, 0, xproto.WindowClassInputOutput, visual,
			xproto.CwBackPixel|xproto.CwBorderPixel|xproto.CwOverrideRedirect|xproto.CwEventMask|xproto.CwColormap,
			[]uint32{0, 0, override, mask, uint32(cmap)})
		gc, _ := xproto.NewGcontextId(c)
		xproto.CreateGC(c, gc, xproto.Drawable(w), 0, nil)
		return w, gc
	}
	d.win, d.gc = argb(0, xproto.EventMaskExposure|xproto.EventMaskEnterWindow|xproto.EventMaskLeaveWindow|
		xproto.EventMaskPointerMotion|xproto.EventMaskButtonPress)
	d.tip, d.tipGC = argb(1, 0)
	d.menuWin, d.menuGC = argb(1, xproto.EventMaskExposure)
	d.edge, _ = xproto.NewWindowId(c)
	xproto.CreateWindow(c, 0, d.edge, scr.Root, 0, 0, 1, 1, 0, xproto.WindowClassInputOnly, 0,
		xproto.CwOverrideRedirect|xproto.CwEventMask,
		[]uint32{1, xproto.EventMaskEnterWindow | xproto.EventMaskLeaveWindow})

	for _, w := range []xproto.Window{d.win, d.tip, d.menuWin} {
		d.x.setStr(w, "WM_CLASS", "STRING", "fridock\x00Fridock\x00")
		d.x.setStr(w, "_NET_WM_NAME", "UTF8_STRING", "fridock")
	}
	d.x.set32(d.win, "_NET_WM_WINDOW_TYPE", xproto.AtomAtom, uint32(d.x.atom("_NET_WM_WINDOW_TYPE_DOCK")))
	d.x.set32(d.tip, "_NET_WM_WINDOW_TYPE", xproto.AtomAtom, uint32(d.x.atom("_NET_WM_WINDOW_TYPE_TOOLTIP")))
	d.x.set32(d.menuWin, "_NET_WM_WINDOW_TYPE", xproto.AtomAtom, uint32(d.x.atom("_NET_WM_WINDOW_TYPE_POPUP_MENU")))
	d.x.set32(d.win, "WM_HINTS", xproto.AtomWmHints, 1, 0, 0, 0, 0, 0, 0, 0, 0) // never takes focus
	d.apply()
	return d, nil
}

// apply builds everything that depends on the config.
func (d *Dock) apply() {
	d.fonts, d.thin = openFonts(d.cfg.Font, true), openFonts(d.cfg.Font, false)
	d.items = nil
	for _, s := range d.cfg.Items {
		it := &Item{pinned: true}
		switch s {
		case "clock", "battery", "keyboard", "wifi", "volume":
			it.widget = s
		default:
			it.app = findApp(s)
			if it.app == nil {
				log.Printf("item %q: no such .desktop file", s)
				continue
			}
			it.name = it.app.Name
			it.icon = d.appIcon(it.app, 0)
		}
		d.items = append(d.items, it)
	}
	if d.xkb != nil {
		d.group = d.xkb.group()
	}
	d.syncVolume()
	d.setupTray()
	d.readClients()
	d.readActive()
	d.hide()
	if !d.cfg.Autohide {
		d.show()
	}
	debug.FreeOSMemory()
}

func (d *Dock) appIcon(a *App, w xproto.Window) *image.RGBA {
	name := a.Icon
	if o := d.cfg.Icons[a.ID]; o != "" {
		name = o
	}
	if img := loadIcon(findIcon(name, d.cfg.IconTheme, d.cfg.IconSize), d.cfg.IconSize); img != nil {
		return img
	}
	if w != 0 {
		if img := d.x.windowIcon(w, d.cfg.IconSize); img != nil {
			return img
		}
	}
	return letterIcon(d.fonts, a.Name, d.cfg.IconSize)
}

// --- windows ---

func (d *Dock) readClients() {
	d.stack = nil
	for _, v := range d.x.prop32(d.x.root, "_NET_CLIENT_LIST_STACKING") {
		d.stack = append(d.stack, xproto.Window(v))
	}
	d.order = nil
	seen := map[xproto.Window]bool{}
	for _, v := range d.x.prop32(d.x.root, "_NET_CLIENT_LIST") {
		w := xproto.Window(v)
		if w == d.win {
			continue
		}
		seen[w] = true
		d.order = append(d.order, w)
		if d.clients[w] == nil {
			xproto.ChangeWindowAttributes(d.x.Conn, w, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange})
			d.readClient(w)
		}
	}
	for w := range d.clients {
		if !seen[w] {
			delete(d.clients, w)
		}
	}
	d.assign()
}

func (d *Dock) readClient(w xproto.Window) {
	in, cl := d.x.wmClass(w)
	d.clients[w] = &client{in, cl, d.x.skip(w), d.x.urgent(w)}
}

func (d *Dock) readActive() {
	d.active = 0
	if v := d.x.prop32(d.x.root, "_NET_ACTIVE_WINDOW"); len(v) > 0 {
		d.active = xproto.Window(v[0])
	}
}

// assign gives every window to a pinned app, or to a temporary item.
func (d *Dock) assign() {
	for _, it := range d.items {
		it.wins, it.urgent = nil, false
	}
	for _, w := range d.order {
		c := d.clients[w]
		if c.skip {
			continue
		}
		it := d.itemFor(c)
		if it == nil {
			it = d.newItem(w, c)
			d.items = append(d.items, it)
		}
		it.wins = append(it.wins, w)
		it.urgent = it.urgent || c.urgent
	}
	d.items = slices.DeleteFunc(d.items, func(it *Item) bool { return !it.pinned && len(it.wins) == 0 })
}

func (d *Dock) itemFor(c *client) (best *Item) {
	top := 0
	for _, it := range d.items {
		s := 0
		if it.app != nil {
			s = it.app.score(c.instance, c.class)
		} else if it.widget == "" && it.tray == nil && strings.EqualFold(it.class, c.class) {
			s = 1
		}
		if s > top {
			best, top = it, s
		}
	}
	return best
}

func (d *Dock) newItem(w xproto.Window, c *client) *Item {
	if a := findAppForWindow(c.instance, c.class); a != nil {
		return &Item{app: a, name: a.Name, icon: d.appIcon(a, w)}
	}
	it := &Item{class: c.class, name: c.class, icon: d.x.windowIcon(w, d.cfg.IconSize)}
	if it.name == "" {
		it.name = "?"
	}
	if it.icon == nil {
		it.icon = letterIcon(d.fonts, it.name, d.cfg.IconSize)
	}
	return it
}

// --- geometry ---

func (d *Dock) vertical() bool { return d.cfg.Position == "left" || d.cfg.Position == "right" }

func (d *Dock) thickness() int { return d.cfg.IconSize + 2*(d.cfg.IconSize/5) }

func (d *Dock) readScreen() {
	d.screen = image.Rectangle{}
	if r, err := randr.GetOutputPrimary(d.x.Conn, d.x.root).Reply(); err == nil && r.Output != 0 {
		if o, err := randr.GetOutputInfo(d.x.Conn, r.Output, 0).Reply(); err == nil && o.Crtc != 0 {
			if c, err := randr.GetCrtcInfo(d.x.Conn, o.Crtc, 0).Reply(); err == nil {
				d.screen = image.Rect(int(c.X), int(c.Y), int(c.X)+int(c.Width), int(c.Y)+int(c.Height))
			}
		}
	}
	if d.screen.Empty() {
		if g, err := xproto.GetGeometry(d.x.Conn, xproto.Drawable(d.x.root)).Reply(); err == nil {
			d.screen = image.Rect(0, 0, int(g.Width), int(g.Height))
		}
	}
}

// place finds the screen and moves the dock and the edge trigger to it.
func (d *Dock) place() {
	d.readScreen()
	s, t := d.screen, d.thickness()
	long := s.Dx()
	if d.vertical() {
		long = s.Dy()
	}
	if !d.cfg.Fill {
		long = min(long, d.wantLen())
	}
	r, e := s, s
	switch d.cfg.Position {
	case "left":
		r.Max.X, e.Max.X = s.Min.X+t, s.Min.X+1
	case "right":
		r.Min.X, e.Min.X = s.Max.X-t, s.Max.X-1
	case "top":
		r.Max.Y, e.Max.Y = s.Min.Y+t, s.Min.Y+1
	case "bottom":
		r.Min.Y, e.Min.Y = s.Max.Y-t, s.Max.Y-1
	}
	if d.vertical() {
		r.Min.Y += (s.Dy() - long) / 2
		r.Max.Y = r.Min.Y + long
	} else {
		r.Min.X += (s.Dx() - long) / 2
		r.Max.X = r.Min.X + long
	}
	d.w, d.h = r.Dx(), r.Dy()
	d.move(d.win, r)
	d.move(d.edge, e)
	// WM_NORMAL_HINTS: user and program position and size, so the WM keeps ours.
	n := make([]uint32, 18)
	n[0], n[1], n[2], n[3], n[4] = 1|2|4|8, uint32(r.Min.X), uint32(r.Min.Y), uint32(d.w), uint32(d.h)
	d.x.set32(d.win, "WM_NORMAL_HINTS", xproto.AtomWmSizeHints, n...)
	d.x.set32(d.win, "_NET_WM_DESKTOP", xproto.AtomCardinal, 0xffffffff)
	if d.cfg.Autohide {
		xproto.DeleteProperty(d.x.Conn, d.win, d.x.atom("_NET_WM_STRUT"))
	} else {
		strut := make([]uint32, 4)
		strut[slices.Index([]string{"left", "right", "top", "bottom"}, d.cfg.Position)] = uint32(t)
		d.x.set32(d.win, "_NET_WM_STRUT", xproto.AtomCardinal, strut...)
	}
}

func (d *Dock) move(w xproto.Window, r image.Rectangle) {
	xproto.ConfigureWindow(d.x.Conn, w,
		xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowWidth|xproto.ConfigWindowHeight,
		[]uint32{uint32(r.Min.X), uint32(r.Min.Y), uint32(r.Dx()), uint32(r.Dy())})
}

func (d *Dock) cell() int { return d.cfg.IconSize + d.cfg.IconSize/4 }

func (d *Dock) itemAt(x, y int16) int {
	for i, s := range d.layout().slots {
		if (image.Point{int(x), int(y)}).In(s) {
			return i
		}
	}
	return -1
}

// --- show and hide ---

func (d *Dock) show() {
	d.showT.Stop()
	if d.shown {
		return
	}
	d.shown = true
	d.place()
	xproto.UnmapWindow(d.x.Conn, d.edge)
	xproto.MapWindow(d.x.Conn, d.win)
	d.animate(true)
	d.schedule()
	if d.hasWidget("wifi") {
		d.refreshWifi()
		d.pollWifi()
	}
	d.pollVolume()
	if d.cfg.Autohide {
		d.hideT.Reset(d.cfg.HideDelay) // in case the pointer has already gone
	}
}

func (d *Dock) hide() {
	d.closeMenu()
	d.hideT.Stop()
	d.tickT.Stop()
	d.wifiT.Stop()
	d.volumeT.Stop()
	d.setHover(-1)
	if d.shown {
		d.animate(false)
	}
	d.shown = false
	xproto.UnmapWindow(d.x.Conn, d.win)
	d.place()
	if d.cfg.Autohide {
		xproto.MapWindow(d.x.Conn, d.edge)
		d.raiseEdge()
	}
	debug.FreeOSMemory()
}

func (d *Dock) raiseEdge() {
	xproto.ConfigureWindow(d.x.Conn, d.edge, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
}

func (d *Dock) animate(in bool) {
	img := d.render()
	steps := int(d.cfg.Animation / (16 * time.Millisecond))
	frame := image.NewRGBA(img.Rect)
	for i := 1; i <= steps; i++ {
		p := float64(i) / float64(steps)
		if in {
			p = 1 - p
		}
		off := int(p * p * float64(d.thickness()))
		var pt image.Point
		switch d.cfg.Position {
		case "left":
			pt.X = off
		case "right":
			pt.X = -off
		case "top":
			pt.Y = off
		case "bottom":
			pt.Y = -off
		}
		clear(frame.Pix)
		draw.Draw(frame, frame.Rect, img, pt, draw.Src)
		d.x.put(d.win, d.gc, frame)
		d.x.Sync()
		time.Sleep(16 * time.Millisecond)
	}
	if in {
		d.x.put(d.win, d.gc, img)
	}
}

func (d *Dock) pointerInside() bool {
	r, err := xproto.QueryPointer(d.x.Conn, d.x.root).Reply()
	if err != nil {
		return false
	}
	s := d.screen
	p := image.Pt(int(r.RootX), int(r.RootY))
	t := d.thickness()
	along := func(v, lo, hi, long int) bool { m := (lo + hi - long) / 2; return v >= m && v < m+long }
	switch d.cfg.Position {
	case "left":
		return p.X < s.Min.X+t && p.X >= s.Min.X && along(p.Y, s.Min.Y, s.Max.Y, d.h)
	case "right":
		return p.X >= s.Max.X-t && p.X < s.Max.X && along(p.Y, s.Min.Y, s.Max.Y, d.h)
	case "top":
		return p.Y < s.Min.Y+t && p.Y >= s.Min.Y && along(p.X, s.Min.X, s.Max.X, d.w)
	}
	return p.Y >= s.Max.Y-t && p.Y < s.Max.Y && along(p.X, s.Min.X, s.Max.X, d.w)
}

// schedule wakes the dock for the next minute. A hidden dock never wakes up on its own.
func (d *Dock) schedule() {
	now := time.Now()
	d.tickT.Reset(now.Truncate(time.Minute).Add(time.Minute + 50*time.Millisecond).Sub(now))
}

// --- drawing ---

func (d *Dock) redraw() {
	if d.shown {
		d.x.put(d.win, d.gc, d.render())
	}
}

func (d *Dock) render() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, d.w, d.h))
	rad := float64(d.cfg.IconSize) / 4
	if d.cfg.Fill {
		rad = 0
	}
	roundRect(img, img.Rect, rad, d.cfg.Background)
	lay := d.layout()
	if lay.tray >= 0 {
		d.shade(img, lay.tray)
	}
	for i, it := range d.items {
		s, size := lay.slots[i], d.cfg.IconSize
		small := d.inTray(it)
		if small {
			size = d.smallIcon()
		}
		size = min(size, s.Dx(), s.Dy())
		c := s.Min.Add(s.Size().Div(2))
		at := image.Rect(c.X-size/2, c.Y-size/2, c.X-size/2+size, c.Y-size/2+size)
		mark := at.Inset(-size / 12)
		if small {
			mark = s.Inset(1)
			if it.widget == "clock" {
				at = s.Inset(3)
			}
		}
		active := slices.Contains(it.wins, d.active)
		if active {
			roundRect(img, mark, float64(size)/6, d.cfg.Highlight)
		}
		if i == d.hover {
			h := d.cfg.Highlight
			h.A /= 2
			roundRect(img, mark, float64(size)/6, h)
		}
		draw := it.widget
		if small && draw != "" {
			draw = "tray " + draw
		}
		switch draw {
		case "tray clock":
			d.trayClock(img, at)
		case "tray battery":
			d.trayBattery(img, at)
		case "tray keyboard":
			d.trayKeyboard(img, at)
		case "tray wifi":
			d.trayWifi(img, at)
		case "tray volume":
			d.trayVolume(img, at)
		case "clock":
			d.drawClock(img, at)
		case "battery":
			d.drawBattery(img, at)
		case "keyboard":
			d.drawKeyboard(img, at)
		case "wifi":
			d.drawWifi(img, at)
		case "volume":
			d.drawVolume(img, at)
		default:
			drawIcon(img, it.icon, at)
			if it.tray != nil && it.tray.props.status == "NeedsAttention" {
				d.drawAttention(img, at)
			}
		}
		d.drawMarks(img, s, it, active)
	}
	return img
}

// drawMarks draws a bar for the active app and a dot per window (up to three) for the others.
func (d *Dock) drawMarks(img *image.RGBA, s image.Rectangle, it *Item, active bool) {
	n := min(len(it.wins), 3)
	if n == 0 {
		return
	}
	size, col := max(3, d.cfg.IconSize/12), d.cfg.Accent
	if it.urgent {
		col = color.NRGBA{0xff, 0x9f, 0x43, 0xff}
	}
	long, step := size, size*2
	if active {
		n, long = 1, d.cfg.IconSize/2
	}
	c := s.Min.Add(s.Size().Div(2))
	for i := range n {
		o := (2*i-(n-1))*step/2 - long/2
		var r image.Rectangle
		switch d.cfg.Position {
		case "left":
			r = image.Rect(1, c.Y+o, 1+size, c.Y+o+long)
		case "right":
			r = image.Rect(d.w-1-size, c.Y+o, d.w-1, c.Y+o+long)
		case "top":
			r = image.Rect(c.X+o, 1, c.X+o+long, 1+size)
		case "bottom":
			r = image.Rect(c.X+o, d.h-1-size, c.X+o+long, d.h-1)
		}
		roundRect(img, r, float64(size)/2, col)
	}
}

func (d *Dock) drawClock(img *image.RGBA, r image.Rectangle) {
	now, s := time.Now(), r.Dx()
	cx := r.Min.X + s/2
	d.fonts.center(img, now.Format("15:04"), cx, r.Min.Y+s*38/100, s*42/100, s+s/6, d.cfg.Text)
	d.fonts.center(img, now.Format("02.01"), cx, r.Min.Y+s*78/100, s*27/100, s, d.cfg.Text)
}

func battery() (percent int, charging, ok bool) {
	dirs, _ := filepath.Glob("/sys/class/power_supply/BAT*")
	for _, dir := range dirs {
		b, err := os.ReadFile(dir + "/capacity")
		if err != nil {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		st, _ := os.ReadFile(dir + "/status")
		s := strings.TrimSpace(string(st))
		return min(n, 100), s == "Charging" || s == "Full" || s == "Not charging", true
	}
	return 0, false, false
}

func (d *Dock) drawBattery(img *image.RGBA, r image.Rectangle) {
	pct, charging, ok := battery()
	s := r.Dx()
	body := image.Rect(r.Min.X+s*4/100, r.Min.Y+s*26/100, r.Max.X-s*10/100, r.Max.Y-s*26/100)
	line := max(2, s/20)
	roundRect(img, image.Rect(body.Max.X, r.Min.Y+s*41/100, body.Max.X+s*7/100, r.Max.Y-s*41/100), 1, d.cfg.Text)
	roundRect(img, body, float64(s)/9, d.cfg.Text)
	in := body.Inset(line)
	roundRect(img, in, float64(s)/9-float64(line), color.NRGBA{0x2e, 0x34, 0x36, 0xff})
	text := "?"
	if ok {
		col := color.NRGBA{0x5a, 0x6b, 0x7d, 0xff}
		switch {
		case charging:
			col = color.NRGBA{0x3d, 0x99, 0x50, 0xff}
		case pct <= 15:
			col = color.NRGBA{0xc8, 0x3c, 0x3c, 0xff}
		}
		fill := in
		fill.Max.X = in.Min.X + in.Dx()*pct/100
		roundRect(img, fill, float64(s)/9-float64(line), col)
		text = strconv.Itoa(pct)
	}
	d.fonts.center(img, text, (body.Min.X+body.Max.X)/2, r.Min.Y+s/2, s*32/100, in.Dx(), color.White)
}

func (d *Dock) layouts() []string {
	p := strings.Split(string(d.x.prop(d.x.root, "_XKB_RULES_NAMES", 256)), "\x00")
	if len(p) < 3 {
		return nil
	}
	return strings.Split(p[2], ",")
}

// layoutName is the short name of the active layout, such as EN.
func (d *Dock) layoutName() string {
	text := "?"
	if l := d.layouts(); d.group < len(l) {
		text = strings.ToUpper(l[d.group])
		if text == "US" || text == "GB" {
			text = "EN"
		}
	}
	return text
}

// pollWifi repaints the icon if the connection has changed, and runs only while the dock is visible.
func (d *Dock) pollWifi() {
	if !d.shown {
		return
	}
	if now := d.wifiLook(); now != d.wifiSeen {
		d.wifiSeen = now
		d.refreshWifi()
	}
	d.wifiT.Reset(2 * time.Second)
}

type wifiLook struct{ on, connected bool }

func (d *Dock) wifiLook() wifiLook { return wifiLook{readRadio().on, wifiConnected()} }

func (d *Dock) drawWifi(img *image.RGBA, r image.Rectangle) {
	look, s := d.wifiLook(), float64(r.Dx())
	col := d.cfg.Text
	switch {
	case d.wifi.busy != "" && look.on:
		col = d.cfg.Accent
	case !look.on || !look.connected:
		col.A = uint8(int(col.A) * 2 / 5)
	}
	fan(img, float64(r.Min.X)+s/2, float64(r.Min.Y)+s*.76, s, col)
	if !look.on {
		slash(img, r, s*.05, d.cfg.Text)
	}
	if d.wifi.err != "" {
		q := r.Dx() / 5
		roundRect(img, image.Rect(r.Max.X-q-2, r.Max.Y-q-4, r.Max.X-2, r.Max.Y-4), float64(q), color.NRGBA{0xe5, 0x48, 0x4d, 0xff})
	}
}

func (d *Dock) drawKeyboard(img *image.RGBA, r image.Rectangle) {
	text, s := d.layoutName(), r.Dx()
	key := image.Rect(r.Min.X+s*6/100, r.Min.Y+s*18/100, r.Max.X-s*6/100, r.Max.Y-s*18/100)
	line := max(2, s/20)
	roundRect(img, key, float64(s)*.14, d.cfg.Text)
	roundRect(img, key.Inset(line), float64(s)*.14-float64(line), color.NRGBA{0x2e, 0x34, 0x36, 0xff})
	d.fonts.center(img, text, r.Min.X+s/2, r.Min.Y+s/2, s*38/100, key.Dx()-2*line, d.cfg.Text)
}

// --- tooltip ---

func (d *Dock) setHover(i int) {
	if i == d.hover {
		return
	}
	d.hover = i
	xproto.UnmapWindow(d.x.Conn, d.tip)
	d.redraw()
	if i < 0 || !d.cfg.Tooltips {
		return
	}
	it := d.items[i]
	text := it.name
	switch it.widget {
	case "clock":
		text = time.Now().Format("Monday, 2 January 2006")
	case "battery":
		text = "No battery"
		if p, charging, ok := battery(); ok {
			text = fmt.Sprintf("Battery %d%%", p)
			if charging {
				text += ", plugged in"
			}
		}
	case "keyboard":
		text = "Keyboard layout"
	case "volume":
		text = d.volume.describe()
	case "wifi":
		look := d.wifiLook()
		switch {
		case d.wifi.busy != "":
			text = "Connecting to " + printable(d.wifi.busy) + "…"
		case d.wifi.err != "":
			text = "Wi-Fi: " + d.wifi.err
		case !look.on:
			text = "Wi-Fi is off"
		case !look.connected:
			text = "Wi-Fi: not connected"
		case d.wifi.ssid != "":
			text = "Wi-Fi: " + printable(d.wifi.ssid)
		default:
			text = "Wi-Fi: connected"
		}
	default:
		if len(it.wins) == 1 {
			text = d.x.title(it.wins[0])
		} else if len(it.wins) > 1 {
			text = fmt.Sprintf("%s (%d)", it.name, len(it.wins))
		}
	}
	d.showTip(text, i)
}

func (d *Dock) showTip(text string, i int) {
	const px, pad = 14, 8
	text = d.fonts.clip(text, px, d.screen.Dx()/3)
	w, h := d.fonts.width(text, px)+2*pad, px+2*pad
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := d.cfg.Background
	bg.A = 0xe6
	roundRect(img, img.Rect, 6, bg)
	d.fonts.center(img, text, w/2, h/2, px, w, d.cfg.Text)

	d.move(d.tip, d.beside(i, w, h))
	xproto.ConfigureWindow(d.x.Conn, d.tip, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
	xproto.MapWindow(d.x.Conn, d.tip)
	d.x.put(d.tip, d.tipGC, img)
}

// beside returns a w x h area next to item i, kept on the screen.
func (d *Dock) beside(i, w, h int) image.Rectangle {
	sl, s, t := d.layout().slots[i], d.screen, d.thickness()
	mid := sl.Min.Add(sl.Size().Div(2))
	p := image.Pt(s.Min.X+(s.Dx()-d.w)/2+mid.X-w/2, s.Min.Y+(s.Dy()-d.h)/2+mid.Y-h/2)
	switch d.cfg.Position {
	case "left":
		p.X = s.Min.X + t + 6
	case "right":
		p.X = s.Max.X - t - 6 - w
	case "top":
		p.Y = s.Min.Y + t + 6
	case "bottom":
		p.Y = s.Max.Y - t - 6 - h
	}
	p.X = max(s.Min.X, min(p.X, s.Max.X-w))
	p.Y = max(s.Min.Y, min(p.Y, s.Max.Y-h))
	return image.Rect(p.X, p.Y, p.X+w, p.Y+h)
}

// --- input ---

func (d *Dock) click(e xproto.ButtonPressEvent) {
	i := d.itemAt(e.EventX, e.EventY)
	if i < 0 {
		return
	}
	it := d.items[i]
	if it.tray != nil {
		d.clickTray(i, e)
		return
	}
	if e.Detail == 3 || (e.Detail == 1 && it.widget == "wifi") {
		d.openMenu(i, e.Time)
		return
	}
	if it.widget == "keyboard" {
		if n := len(d.layouts()); e.Detail == 1 && n > 0 && d.xkb != nil {
			d.xkb.lock((d.group + 1) % n)
		}
		return
	}
	if it.widget == "volume" {
		d.clickVolume(byte(e.Detail))
		return
	}
	if it.widget != "" {
		return
	}
	switch {
	case e.Detail == 2 || (e.Detail == 1 && len(it.wins) == 0):
		if it.app != nil {
			d.launch(it)
		}
	case e.Detail == 1 || e.Detail == 4 || e.Detail == 5:
		if len(it.wins) == 0 {
			return
		}
		at := slices.Index(it.wins, d.active)
		switch {
		case at < 0:
			d.activate(d.topmost(it.wins), e.Time)
		case len(it.wins) > 1:
			step := 1
			if e.Detail == 4 {
				step = len(it.wins) - 1
			}
			d.activate(it.wins[(at+step)%len(it.wins)], e.Time)
		case e.Detail == 1:
			d.x.ask(d.active, "WM_CHANGE_STATE", 3) // iconify
		}
	}
}

func (d *Dock) topmost(wins []xproto.Window) xproto.Window {
	for _, w := range slices.Backward(d.stack) {
		if slices.Contains(wins, w) {
			return w
		}
	}
	return wins[0]
}

func (d *Dock) activate(w xproto.Window, t xproto.Timestamp) {
	d.x.ask(w, "_NET_ACTIVE_WINDOW", 2, uint32(t), uint32(d.active))
}

func (d *Dock) handle(ev xgb.Event) {
	if d.menuEvent(ev) {
		return
	}
	switch e := ev.(type) {
	case xproto.EnterNotifyEvent:
		if e.Event == d.edge {
			if !d.x.hasAtom(d.active, "_NET_WM_STATE", "_NET_WM_STATE_FULLSCREEN") {
				d.showT.Reset(d.cfg.ShowDelay)
			}
		} else {
			d.hideT.Stop()
			d.setHover(d.itemAt(e.EventX, e.EventY))
		}
	case xproto.LeaveNotifyEvent:
		if e.Event == d.edge {
			d.showT.Stop()
		} else if e.Mode == xproto.NotifyModeNormal {
			d.setHover(-1)
			if d.cfg.Autohide {
				d.hideT.Reset(d.cfg.HideDelay)
			}
		}
	case xproto.MotionNotifyEvent:
		d.hideT.Stop()
		d.setHover(d.itemAt(e.EventX, e.EventY))
	case xproto.ButtonPressEvent:
		d.click(e)
	case xproto.ExposeEvent:
		if e.Count == 0 {
			d.redraw()
		}
	case xproto.PropertyNotifyEvent:
		d.property(e)
	case xkbEvent:
		if e.kind == xkbStateNotify && int(e.group) != d.group {
			d.group = int(e.group)
			d.redraw()
			if d.menu != nil && d.menu.prompt != nil {
				d.drawMenu()
			}
		}
	case randr.ScreenChangeNotifyEvent:
		d.relayout()
	case xproto.ConfigureNotifyEvent:
		if e.Window == d.x.root {
			d.relayout()
		}
	}
}

func (d *Dock) relayout() {
	d.place()
	d.redraw()
}

func (d *Dock) property(e xproto.PropertyNotifyEvent) {
	switch e.Atom {
	case d.x.atom("_NET_CLIENT_LIST"), d.x.atom("_NET_CLIENT_LIST_STACKING"):
		n := len(d.items)
		d.readClients()
		if len(d.items) != n {
			d.setHover(-1)
			if !d.cfg.Fill {
				d.place()
			}
		}
		if !d.shown && d.cfg.Autohide {
			d.raiseEdge()
		}
	case d.x.atom("_NET_ACTIVE_WINDOW"):
		d.readActive()
	case d.x.atom("_XKB_RULES_NAMES"):
	case xproto.AtomWmClass, xproto.AtomWmHints, d.x.atom("_NET_WM_STATE"), d.x.atom("_NET_WM_WINDOW_TYPE"):
		if d.clients[e.Window] == nil {
			return
		}
		d.readClient(e.Window)
		d.assign()
	default:
		return
	}
	d.redraw()
}
