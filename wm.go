package main

import (
	"image"
	"strings"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// X wraps the connection with the EWMH helpers the dock needs.
type X struct {
	*xgb.Conn
	root  xproto.Window
	atoms map[string]xproto.Atom

	hasRes bool // the X-Resource extension can name a window's process
}

func (x *X) atom(name string) xproto.Atom {
	if a, ok := x.atoms[name]; ok {
		return a
	}
	r, err := xproto.InternAtom(x.Conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0
	}
	x.atoms[name] = r.Atom
	return r.Atom
}

func (x *X) prop(w xproto.Window, name string, maxWords uint32) []byte {
	r, err := xproto.GetProperty(x.Conn, false, w, x.atom(name), xproto.GetPropertyTypeAny, 0, maxWords).Reply()
	if err != nil {
		return nil
	}
	return r.Value
}

func (x *X) prop32(w xproto.Window, name string) []uint32 {
	b := x.prop(w, name, 1<<20)
	v := make([]uint32, len(b)/4)
	for i := range v {
		v[i] = xgb.Get32(b[i*4:])
	}
	return v
}

func (x *X) hasAtom(w xproto.Window, prop string, names ...string) bool {
	for _, v := range x.prop32(w, prop) {
		for _, n := range names {
			if xproto.Atom(v) == x.atom(n) {
				return true
			}
		}
	}
	return false
}

func (x *X) set32(w xproto.Window, name string, typ xproto.Atom, vals ...uint32) {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		xgb.Put32(b[i*4:], v)
	}
	xproto.ChangeProperty(x.Conn, xproto.PropModeReplace, w, x.atom(name), typ, 32, uint32(len(vals)), b)
}

func (x *X) setStr(w xproto.Window, name, typ, val string) {
	xproto.ChangeProperty(x.Conn, xproto.PropModeReplace, w, x.atom(name), x.atom(typ), 8, uint32(len(val)), []byte(val))
}

// ask sends a client message about w to the window manager.
func (x *X) ask(w xproto.Window, name string, data ...uint32) {
	data = append(data, make([]uint32, 5-len(data))...)
	ev := xproto.ClientMessageEvent{Format: 32, Window: w, Type: x.atom(name),
		Data: xproto.ClientMessageDataUnionData32New(data)}
	xproto.SendEvent(x.Conn, false, x.root,
		xproto.EventMaskSubstructureNotify|xproto.EventMaskSubstructureRedirect, string(ev.Bytes()))
}

func (x *X) wmClass(w xproto.Window) (instance, class string) {
	p := strings.Split(string(x.prop(w, "WM_CLASS", 256)), "\x00")
	if len(p) > 0 {
		instance = p[0]
	}
	if len(p) > 1 {
		class = p[1]
	}
	return
}

func (x *X) title(w xproto.Window) string {
	if t := x.prop(w, "_NET_WM_NAME", 256); len(t) > 0 {
		return string(t)
	}
	return string(x.prop(w, "WM_NAME", 256))
}

// skip reports windows that do not belong in a dock.
func (x *X) skip(w xproto.Window) bool {
	return x.hasAtom(w, "_NET_WM_STATE", "_NET_WM_STATE_SKIP_TASKBAR") ||
		x.hasAtom(w, "_NET_WM_WINDOW_TYPE", "_NET_WM_WINDOW_TYPE_DOCK", "_NET_WM_WINDOW_TYPE_DESKTOP",
			"_NET_WM_WINDOW_TYPE_SPLASH", "_NET_WM_WINDOW_TYPE_TOOLBAR", "_NET_WM_WINDOW_TYPE_MENU")
}

func (x *X) urgent(w xproto.Window) bool {
	if x.hasAtom(w, "_NET_WM_STATE", "_NET_WM_STATE_DEMANDS_ATTENTION") {
		return true
	}
	h := x.prop32(w, "WM_HINTS")
	return len(h) > 0 && h[0]&(1<<8) != 0
}

// windowIcon picks the smallest _NET_WM_ICON image that covers size, or the largest one.
func (x *X) windowIcon(w xproto.Window, size int) *image.RGBA {
	v := x.prop32(w, "_NET_WM_ICON")
	var best []uint32
	bw, bh := 0, 0
	for len(v) > 2 {
		iw, ih := int(v[0]), int(v[1])
		if iw <= 0 || ih <= 0 || iw > 4096 || ih > 4096 || len(v)-2 < iw*ih {
			break
		}
		if bw == 0 || (bw < size && iw > bw) || (iw >= size && iw < bw) {
			best, bw, bh = v[2:2+iw*ih], iw, ih
		}
		v = v[2+iw*ih:]
	}
	if best == nil {
		return nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, bw, bh))
	for i, p := range best {
		img.Pix[i*4], img.Pix[i*4+1], img.Pix[i*4+2], img.Pix[i*4+3] = byte(p>>16), byte(p>>8), byte(p), byte(p>>24)
	}
	return fit(img, size)
}

// put uploads img to an ARGB window, in strips that fit the X request limit.
func (x *X) put(w xproto.Window, gc xproto.Gcontext, img *image.RGBA) {
	b := img.Rect
	if b.Empty() {
		return
	}
	rows := max(1, 200000/(b.Dx()*4))
	for y := 0; y < b.Dy(); y += rows {
		n := min(rows, b.Dy()-y)
		src := img.Pix[y*img.Stride : (y+n)*img.Stride]
		buf := make([]byte, len(src))
		for i := 0; i < len(src); i += 4 {
			buf[i], buf[i+1], buf[i+2], buf[i+3] = src[i+2], src[i+1], src[i], src[i+3]
		}
		xproto.PutImage(x.Conn, xproto.ImageFormatZPixmap, xproto.Drawable(w), gc,
			uint16(b.Dx()), uint16(n), 0, int16(y), 0, 32, buf)
	}
}
