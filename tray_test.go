package main

import (
	"bufio"
	"image"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestMenuLabel(t *testing.T) {
	for in, want := range map[string]string{"_Quit": "Quit", "a__b": "a_b", "Sa_ve _as": "Save as", "": ""} {
		if got := menuLabel(in); got != want {
			t.Errorf("menuLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPixmapIcon(t *testing.T) {
	red := pixmap{1, 1, []byte{255, 200, 0, 0}}
	if img := pixmapIcon([]pixmap{{5, 5, []byte{1}}, {-1, 1, nil}, red}, 4); img == nil || img.Pix[0] != 200 || img.Pix[3] != 255 {
		t.Errorf("wrong image: %+v", img)
	}
	if pixmapIcon([]pixmap{{5, 5, []byte{1}}}, 4) != nil {
		t.Error("a broken pixmap was accepted")
	}
}

func node(id int32, props map[string]any) dbus.Variant {
	n := menuNode{ID: id, Props: map[string]dbus.Variant{}, Children: []dbus.Variant{}}
	for k, v := range props {
		n.Props[k] = dbus.MakeVariant(v)
	}
	return dbus.MakeVariant(n)
}

func TestTrayEntries(t *testing.T) {
	sep := map[string]any{"type": "separator"}
	var clicked, opened int32
	list := trayEntries(menuNode{Children: []dbus.Variant{
		node(1, sep),
		node(2, map[string]any{"label": "_Open"}),
		node(3, map[string]any{"label": "Hidden", "visible": false}),
		node(4, sep), node(5, sep),
		node(6, map[string]any{"label": "Mute", "toggle-type": "checkmark", "toggle-state": int32(1)}),
		node(7, map[string]any{"label": "Off", "enabled": false}),
		node(8, map[string]any{"label": "More", "children-display": "submenu"}),
		node(9, sep),
		dbus.MakeVariant("junk"),
	}}, func(id int32, _ uint32) { clicked = id }, func(id int32, _ uint32) { opened = id })
	var labels []string
	for _, e := range list {
		labels = append(labels, e.label)
	}
	if want := []string{"Open", "", "Mute", "Off", "More"}; !slices.Equal(labels, want) {
		t.Fatalf("labels = %q, want %q", labels, want)
	}
	if !list[2].mark || list[3].run != nil || !list[3].dim {
		t.Error("wrong entry state")
	}
	list[0].run(0)
	list[4].run(0)
	if clicked != 2 || opened != 8 {
		t.Errorf("clicked %d, opened %d", clicked, opened)
	}
}

func testDock(pos string, long, apps, icons int) *Dock {
	d := &Dock{hover: -1, cfg: &Config{Position: pos, IconSize: 48, Fill: true, Tray: true}}
	d.w, d.h = d.thickness(), long
	if !d.vertical() {
		d.w, d.h = long, d.thickness()
	}
	for range apps {
		d.items = append(d.items, &Item{})
	}
	for _, w := range []string{"clock", "battery", "keyboard", "wifi", "volume"} {
		d.items = append(d.items, &Item{widget: w})
	}
	for range icons {
		d.items = append(d.items, &Item{tray: &trayIcon{}})
	}
	return d
}

func TestLayout(t *testing.T) {
	for _, pos := range []string{"left", "right", "top", "bottom"} {
		for _, long := range []int{300, 768, 1080} {
			for _, apps := range []int{0, 6, 30} {
				for _, icons := range []int{0, 1, 4, 40} {
					d := testDock(pos, long, apps, icons)
					s := d.layout().slots
					for i, a := range s {
						if a.Empty() || !a.In(image.Rect(0, 0, d.w, d.h)) {
							t.Fatalf("%s %d %d %d: slot %d is %v", pos, long, apps, icons, i, a)
						}
						for j := range i {
							if a.Overlaps(s[j]) {
								t.Fatalf("%s %d %d %d: slots %d and %d overlap", pos, long, apps, icons, i, j)
							}
						}
					}
				}
			}
		}
	}
	d := testDock("left", 1080, 2, 1)
	s := d.layout().slots
	if s[7].Max.Y > s[2].Min.Y || s[1].Max.Y > s[7].Min.Y {
		t.Error("tray icons must be between the apps and the widgets")
	}
}

type fakeItem struct {
	props map[string]dbus.Variant
}

func (f *fakeItem) GetAll(string) (map[string]dbus.Variant, *dbus.Error) { return f.props, nil }

type fakeMenu struct{}

func (fakeMenu) GetLayout(id, depth int32, names []string) (uint32, menuNode, *dbus.Error) {
	return 1, menuNode{Props: map[string]dbus.Variant{}, Children: []dbus.Variant{
		node(7, map[string]any{"label": "_Quit"})}}, nil
}

// TestTrayRegistration runs the tray on a private bus with a fake program.
func TestTrayRegistration(t *testing.T) {
	daemon := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	out, err := daemon.StdoutPipe()
	if err != nil || daemon.Start() != nil {
		t.Skip("no dbus-daemon")
	}
	t.Cleanup(func() { daemon.Process.Kill(); daemon.Wait() })
	addr, _ := bufio.NewReader(out).ReadString('\n')
	addr = strings.TrimSpace(addr)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)

	program := func(id string) *dbus.Conn {
		c, err := dbus.Connect(addr)
		if err != nil {
			t.Fatal(err)
		}
		c.Export(&fakeItem{map[string]dbus.Variant{"Id": dbus.MakeVariant(id), "Status": dbus.MakeVariant("Active"),
			"IconPixmap": dbus.MakeVariant([]pixmap{{1, 1, []byte{255, 1, 2, 3}}})}},
			"/StatusNotifierItem", "org.freedesktop.DBus.Properties")
		return c
	}
	early := program("early") // started before the tray
	defer early.Close()
	early.RequestName(notifierName+"-1-1", dbus.NameFlagDoNotQueue)

	posts := make(chan func())
	var tray *Tray
	tray, err = startTray(func(f func()) { posts <- f }, func() {})
	if err != nil {
		t.Fatal(err)
	}
	wait := func(want ...string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			var ids []string
			for _, i := range tray.icons {
				if i.loaded && len(i.props.iconPix) == 1 {
					ids = append(ids, i.props.id)
				}
			}
			if slices.Equal(ids, want) {
				return
			}
			select {
			case f := <-posts:
				f()
			case <-timeout:
				t.Fatalf("icons = %q, want %q", ids, want)
			}
		}
	}
	wait("early")
	early.Export(fakeMenu{}, "/menu", menuName)
	var rev uint32
	var root menuNode
	if err := call(tray.conn.Object(tray.icons[0].owner, "/menu"), menuName+".GetLayout",
		int32(0), int32(1), []string{}).Store(&rev, &root); err != nil {
		t.Fatal(err)
	}
	if l := trayEntries(root, nil, nil); len(l) != 1 || l[0].label != "Quit" {
		t.Errorf("wrong menu: %+v", l)
	}
	for _, bad := range []any{"x", int32(1), []string{"a"}, []pixmap{}} { // must not panic
		parseTrayProps(map[string]dbus.Variant{"IconPixmap": dbus.MakeVariant(bad), "Menu": dbus.MakeVariant(bad),
			"ToolTip": dbus.MakeVariant(bad), "Title": dbus.MakeVariant(bad)})
	}
	late := program("late")
	w := late.Object(watcherName, watcherPath)
	registered := make(chan error, 1)
	go func() { registered <- w.Call(watcherName+".RegisterStatusNotifierItem", 0, "/StatusNotifierItem").Err }()
	wait("early", "late")
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	late.Close()
	wait("early")

	if _, err := startTray(func(func()) {}, func() {}); err == nil {
		t.Error("a second tray took over the name")
	}
}
