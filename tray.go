package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb/xproto"
)

// The tray follows the StatusNotifierItem protocol: the dock is both the
// watcher, where programs register their icons, and the host that shows them.
const (
	watcherName  = "org.kde.StatusNotifierWatcher"
	watcherPath  = dbus.ObjectPath("/StatusNotifierWatcher")
	notifierName = "org.kde.StatusNotifierItem"
	menuName     = "com.canonical.dbusmenu"
	trayTimeout  = 3 * time.Second
	maxPixmap    = 1024
)

type pixmap struct {
	W, H int32
	Data []byte // ARGB, 4 bytes per pixel
}

// trayProps is the part of a tray icon's properties the dock uses.
type trayProps struct {
	id, title, status   string
	icon, attention     string // icon names or paths
	iconPix, attentionP []pixmap
	themePath           string
	menu                dbus.ObjectPath
	itemIsMenu          bool
}

// trayIcon is one registered program. Only the main loop touches it.
type trayIcon struct {
	name    string // the bus name it registered with
	owner   string // the unique name of its connection
	path    dbus.ObjectPath
	props   trayProps
	loaded  bool
	loading bool
	stale   bool // changed again while loading
	item    *Item
}

func (i *trayIcon) address() string { return i.owner + string(i.path) }

// Tray is the D-Bus side. post runs a function in the main loop, and changed
// is called there after the icons change.
type Tray struct {
	conn    *dbus.Conn
	icons   []*trayIcon
	post    func(func())
	changed func()
}

func call(o dbus.BusObject, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), trayTimeout)
	defer cancel()
	return o.CallWithContext(ctx, method, 0, args...)
}

// startTray connects to the session bus and claims the tray.
func startTray(post func(func()), changed func()) (*Tray, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	t := &Tray{conn: conn, post: post, changed: changed}
	if err := t.claim(); err != nil {
		conn.Close()
		return nil, err
	}
	return t, nil
}

func (t *Tray) claim() error {
	for iface, v := range map[string]any{watcherName: &watcher{t}, "org.freedesktop.DBus.Properties": &watcherProps{t}} {
		if err := t.conn.Export(v, watcherPath, iface); err != nil {
			return err
		}
	}
	signals := make(chan *dbus.Signal, 64)
	t.conn.Signal(signals)
	// The empty third argument means that the name has lost its owner.
	if err := t.conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(2, "")); err != nil {
		return err
	}
	if err := t.conn.AddMatchSignal(dbus.WithMatchInterface(notifierName)); err != nil {
		return err
	}
	r, err := t.conn.RequestName(watcherName, dbus.NameFlagDoNotQueue)
	if err != nil {
		return err
	}
	if r != dbus.RequestNameReplyPrimaryOwner {
		return errors.New("another program already provides it")
	}
	t.conn.RequestName(fmt.Sprintf("org.kde.StatusNotifierHost-%d", os.Getpid()), dbus.NameFlagDoNotQueue)
	t.conn.Emit(watcherPath, watcherName+".StatusNotifierHostRegistered")
	go t.listen(signals)
	go t.adopt()
	return nil
}

func (t *Tray) close() { t.conn.Close() }

// adopt finds icons that were registered before the dock started.
func (t *Tray) adopt() {
	var names []string
	if call(t.conn.BusObject(), "org.freedesktop.DBus.ListNames").Store(&names) != nil {
		return
	}
	for _, n := range names {
		if strings.HasPrefix(n, notifierName+"-") {
			t.register(n, "/StatusNotifierItem")
		}
	}
}

func (t *Tray) listen(signals chan *dbus.Signal) {
	for s := range signals {
		if s.Name == "org.freedesktop.DBus.NameOwnerChanged" {
			if name, ok := s.Body[0].(string); ok {
				t.post(func() {
					t.remove(func(i *trayIcon) bool { return i.name == name || i.owner == name })
				})
			}
		} else if strings.HasPrefix(s.Name, notifierName+".") {
			t.post(func() {
				for _, i := range t.icons {
					if i.owner == s.Sender && i.path == s.Path {
						t.load(i)
					}
				}
			})
		}
	}
	t.post(func() { t.remove(func(*trayIcon) bool { return true }) }) // the bus is gone
}

// register adds an icon. It blocks, so it must not run in the main loop.
func (t *Tray) register(name string, path dbus.ObjectPath) {
	owner := name
	if !strings.HasPrefix(name, ":") {
		if call(t.conn.BusObject(), "org.freedesktop.DBus.GetNameOwner", name).Store(&owner) != nil {
			return
		}
	}
	t.post(func() {
		n := &trayIcon{name: name, owner: owner, path: path}
		for _, i := range t.icons {
			if i.address() == n.address() {
				t.load(i)
				return
			}
		}
		t.icons = append(t.icons, n)
		t.load(n)
		t.conn.Emit(watcherPath, watcherName+".StatusNotifierItemRegistered", n.address())
	})
}

func (t *Tray) remove(gone func(*trayIcon) bool) {
	n := len(t.icons)
	t.icons = slices.DeleteFunc(t.icons, func(i *trayIcon) bool {
		if gone(i) {
			t.conn.Emit(watcherPath, watcherName+".StatusNotifierItemUnregistered", i.address())
			return true
		}
		return false
	})
	if len(t.icons) != n {
		t.changed()
	}
}

// load reads the properties of i. A burst of changes ends in one more read.
func (t *Tray) load(i *trayIcon) {
	if i.loading {
		i.stale = true
		return
	}
	i.loading, i.stale = true, false
	go func() {
		var all map[string]dbus.Variant
		err := call(t.conn.Object(i.owner, i.path), "org.freedesktop.DBus.Properties.GetAll", notifierName).Store(&all)
		t.post(func() {
			i.loading = false
			if err == nil {
				i.props, i.loaded = parseTrayProps(all), true
				t.changed()
			} else if !i.loaded && !i.stale {
				t.remove(func(o *trayIcon) bool { return o == i })
			}
			if i.stale {
				t.load(i)
			}
		})
	}()
}

func parseTrayProps(m map[string]dbus.Variant) (p trayProps) {
	str := func(k string) string { s, _ := m[k].Value().(string); return s }
	pix := func(k string) (l []pixmap) {
		if v, ok := m[k]; !ok || v.Store(&l) != nil {
			return nil
		}
		return l
	}
	p.id, p.title, p.status = str("Id"), str("Title"), str("Status")
	p.icon, p.attention, p.themePath = str("IconName"), str("AttentionIconName"), str("IconThemePath")
	p.iconPix, p.attentionP = pix("IconPixmap"), pix("AttentionIconPixmap")
	p.menu, _ = m["Menu"].Value().(dbus.ObjectPath)
	if p.menu == "/" || p.menu == "/NO_DBUSMENU" {
		p.menu = ""
	}
	p.itemIsMenu, _ = m["ItemIsMenu"].Value().(bool)
	if tip, ok := m["ToolTip"].Value().([]any); ok && len(tip) == 4 {
		if s, _ := tip[2].(string); s != "" {
			p.title = s
		}
	}
	if p.title == "" {
		p.title = p.id
	}
	p.title = printable(p.title)
	return p
}

// watcher has the methods that programs call to register.
type watcher struct{ t *Tray }

func (w *watcher) RegisterStatusNotifierItem(service string, from dbus.Sender) *dbus.Error {
	name, path := service, dbus.ObjectPath("/StatusNotifierItem")
	if strings.HasPrefix(service, "/") { // libappindicator sends only the path
		name, path = string(from), dbus.ObjectPath(service)
	}
	if name == "" || !path.IsValid() {
		return dbus.MakeFailedError(errors.New("bad service name"))
	}
	w.t.register(name, path)
	return nil
}

func (w *watcher) RegisterStatusNotifierHost(string) *dbus.Error { return nil }

type watcherProps struct{ t *Tray }

func (w *watcherProps) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	list := make(chan []string, 1)
	w.t.post(func() {
		l := []string{}
		for _, i := range w.t.icons {
			l = append(l, i.address())
		}
		list <- l
	})
	return map[string]dbus.Variant{
		"RegisteredStatusNotifierItems":  dbus.MakeVariant(<-list),
		"IsStatusNotifierHostRegistered": dbus.MakeVariant(true),
		"ProtocolVersion":                dbus.MakeVariant(int32(0)),
	}, nil
}

func (w *watcherProps) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	all, _ := w.GetAll(iface)
	if v, ok := all[name]; ok {
		return v, nil
	}
	return dbus.Variant{}, dbus.MakeFailedError(fmt.Errorf("no property %q", name))
}

// --- icons ---

// pixmapIcon picks the smallest image that covers size, or the largest one.
func pixmapIcon(list []pixmap, size int) *image.RGBA {
	var best *pixmap
	for i := range list {
		p := &list[i]
		if p.W <= 0 || p.H <= 0 || p.W > maxPixmap || p.H > maxPixmap || len(p.Data) != int(p.W)*int(p.H)*4 {
			continue
		}
		if best == nil || (int(best.W) < size && p.W > best.W) || (int(p.W) >= size && p.W < best.W) {
			best = p
		}
	}
	if best == nil {
		return nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, int(best.W), int(best.H)))
	for i := 0; i < len(best.Data); i += 4 {
		a := best.Data[i]
		copy(img.Pix[i:], best.Data[i+1:i+4])
		img.Pix[i+3] = a
	}
	return fit(img, size)
}

// namedIcon looks in the program's own icon directory before the theme.
func namedIcon(name, themePath, theme string, size int) *image.RGBA {
	if name == "" {
		return nil
	}
	if themePath != "" && !filepath.IsAbs(name) {
		if img := loadIcon(filepath.Join(themePath, strings.TrimSuffix(name, ".png")+".png"), size); img != nil {
			return img
		}
		files, _ := filepath.Glob(filepath.Join(themePath, "hicolor", "*", "*", name+".png"))
		for _, f := range files {
			if img := loadIcon(f, size); img != nil {
				return img
			}
		}
	}
	return loadIcon(findIcon(name, theme, size), size)
}

func (d *Dock) trayImage(p *trayProps, size int) *image.RGBA {
	if o := d.cfg.Icons[p.id]; o != "" {
		if img := namedIcon(o, "", d.cfg.IconTheme, size); img != nil {
			return img
		}
	}
	try := func(name string, pix []pixmap) *image.RGBA {
		if img := namedIcon(name, p.themePath, d.cfg.IconTheme, size); img != nil {
			return img
		}
		return pixmapIcon(pix, size)
	}
	if p.status == "NeedsAttention" {
		if img := try(p.attention, p.attentionP); img != nil {
			return img
		}
	}
	if img := try(p.icon, p.iconPix); img != nil {
		return img
	}
	return letterIcon(d.fonts, p.title, size)
}

// --- the dock side ---

// setupTray starts or stops the tray to match the config.
func (d *Dock) setupTray() {
	if !d.cfg.Tray {
		if d.tray != nil {
			d.tray.close()
			d.tray = nil
		}
		return
	}
	if d.tray != nil {
		d.syncTray()
		return
	}
	if d.trayBusy {
		return
	}
	d.trayBusy = true
	d.background(func() func() {
		t, err := startTray(func(f func()) { d.posts <- f }, d.syncTray)
		return func() {
			d.trayBusy = false
			if err != nil {
				log.Print("no tray icons: ", err)
				return
			}
			d.tray = t
			if !d.cfg.Tray { // turned off in the meantime
				d.setupTray()
				return
			}
			d.syncTray()
		}
	})
}

// syncTray makes the dock's items match the registered icons.
func (d *Dock) syncTray() {
	n := len(d.items)
	old := map[*Item]bool{}
	d.items = slices.DeleteFunc(d.items, func(it *Item) bool {
		if it.tray != nil {
			old[it] = true
		}
		return it.tray != nil
	})
	same := true
	if d.tray != nil {
		for _, i := range d.tray.icons {
			if !i.loaded || i.props.status == "Passive" { // passive means that the program hides its icon
				continue
			}
			if i.item == nil {
				i.item = &Item{pinned: true, tray: i}
			}
			i.item.name, i.item.class = i.props.title, i.props.id
			i.item.icon = d.trayImage(&i.props, d.smallIcon())
			d.items = append(d.items, i.item)
			same = same && old[i.item]
		}
	}
	if len(d.items) != n || !same {
		d.setHover(-1)
		if !d.cfg.Fill {
			d.place()
		}
	}
	d.redraw()
}

func (d *Dock) clickTray(i int, e xproto.ButtonPressEvent) {
	it := d.items[i]
	t := it.tray
	o := d.tray.conn.Object(t.owner, t.path)
	send := func(method string, args ...any) { go call(o, notifierName+"."+method, args...) }
	x, y := int32(e.RootX), int32(e.RootY)
	switch e.Detail {
	case 1:
		if t.props.itemIsMenu {
			d.openTrayMenu(it, 0, e.Time)
			return
		}
		d.background(func() func() {
			err := call(o, notifierName+".Activate", x, y).Err
			return func() {
				var de dbus.Error
				if errors.As(err, &de) && de.Name == "org.freedesktop.DBus.Error.UnknownMethod" {
					d.openTrayMenu(it, 0, e.Time) // a program that has only a menu
				}
			}
		})
	case 2:
		send("SecondaryActivate", x, y)
	case 3:
		if t.props.menu == "" {
			send("ContextMenu", x, y)
			return
		}
		d.openTrayMenu(it, 0, e.Time)
	case 4:
		send("Scroll", int32(-120), "vertical")
	case 5:
		send("Scroll", int32(120), "vertical")
	}
}

// menuNode is one level of a program's menu.
type menuNode struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

// openTrayMenu asks the program for a menu, or for the submenu with the given id, and shows it.
func (d *Dock) openTrayMenu(it *Item, id int32, at xproto.Timestamp) {
	if it.tray.props.menu == "" || d.tray == nil {
		return
	}
	o := d.tray.conn.Object(it.tray.owner, it.tray.props.menu)
	d.background(func() func() {
		var update bool
		call(o, menuName+".AboutToShow", id).Store(&update) // some programs fill the menu only now
		var rev uint32
		var root menuNode
		err := call(o, menuName+".GetLayout", id, int32(1), []string{}).Store(&rev, &root)
		return func() {
			i := d.indexOf(it)
			if err != nil {
				log.Printf("menu of %s: %v", it.name, err)
				return
			}
			if i < 0 || !d.shown || d.menu != nil {
				return
			}
			list := trayEntries(root, func(child int32, t uint32) {
				go call(o, menuName+".Event", child, "clicked", dbus.MakeVariant(int32(0)), t)
			}, func(child int32, t uint32) {
				d.openTrayMenu(it, child, xproto.Timestamp(t))
			})
			if id == 0 {
				if own := d.commandEntries(it); len(own) > 0 {
					list = append(append(own, entry{}), list...)
				}
			}
			d.showEntries(i, list, at)
		}
	})
}

// trayEntries turns a program's menu level into menu lines.
func trayEntries(root menuNode, click, open func(id int32, t uint32)) (list []entry) {
	for _, v := range root.Children {
		var n menuNode
		if v.Store(&n) != nil {
			continue
		}
		str := func(k string) string { s, _ := n.Props[k].Value().(string); return s }
		flag := func(k string) bool { b, ok := n.Props[k].Value().(bool); return b || !ok } // true by default
		if !flag("visible") {
			continue
		}
		if str("type") == "separator" {
			if len(list) > 0 && list[len(list)-1].label != "" {
				list = append(list, entry{})
			}
			continue
		}
		e := entry{label: menuLabel(str("label"))}
		if e.label == "" {
			continue
		}
		if s, _ := n.Props["toggle-state"].Value().(int32); s == 1 && str("toggle-type") != "" {
			e.mark = true
		}
		sub := str("children-display") == "submenu"
		if sub {
			e.hint = "›"
		}
		switch {
		case !flag("enabled"):
			e.dim = true
		case sub:
			e.run = func(t uint32) { open(n.ID, t) }
		default:
			e.run = func(t uint32) { click(n.ID, t) }
		}
		list = append(list, e)
	}
	if len(list) > 0 && list[len(list)-1].label == "" {
		list = list[:len(list)-1]
	}
	return list
}

// menuLabel drops the underscores that mark access keys; a double one is a real underscore.
func menuLabel(s string) string {
	parts := strings.Split(s, "__")
	for i := range parts {
		parts[i] = strings.ReplaceAll(parts[i], "_", "")
	}
	return strings.TrimSpace(printable(strings.Join(parts, "_")))
}

// drawAttention marks an icon that wants to be noticed.
func (d *Dock) drawAttention(img *image.RGBA, at image.Rectangle) {
	q := max(6, at.Dx()/4)
	roundRect(img, image.Rect(at.Max.X-q, at.Min.Y, at.Max.X, at.Min.Y+q), float64(q)/2, color.NRGBA{0xff, 0x9f, 0x43, 0xff})
}
