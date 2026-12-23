package main

import (
	"image"
	"strings"

	"github.com/jezek/xgb/xproto"
)

// Prompt asks for a Wi-Fi password in the menu window.
type Prompt struct {
	net  network
	text []byte
	show bool
}

const promptW, promptH = 300, 96

func (d *Dock) openPrompt(it *Item, n network, t uint32) {
	i := d.indexOf(it)
	if i < 0 {
		return
	}
	d.showMenu(&Menu{item: it, prompt: &Prompt{net: n}, hover: -1, rect: d.beside(i, promptW, promptH)}, xproto.Timestamp(t))
}

func validPassword(n int) bool { return n >= 8 && n <= 63 }

func (d *Dock) drawPrompt(img *image.RGBA) {
	p, w := d.menu.prompt, img.Rect.Dx()
	const pad = 12
	d.fonts.left(img, d.fonts.clip("Password for "+p.net.label(), menuPx, w-2*pad-36), pad, 18, menuPx, d.cfg.Text)
	lang := d.layoutName()
	d.fonts.left(img, lang, w-pad-d.fonts.width(lang, 12), 18, 12, d.cfg.Accent)

	field := image.Rect(pad, 34, w-pad, 62)
	roundRect(img, field, 5, d.cfg.Highlight)
	text := string(p.text)
	if !p.show {
		text = strings.Repeat("•", len(p.text))
	}
	for d.fonts.width(text, menuPx) > field.Dx()-20 { // keep the end visible
		text = string([]rune(text)[1:])
	}
	d.fonts.left(img, text, field.Min.X+8, 48, menuPx, d.cfg.Text)
	x := field.Min.X + 9 + d.fonts.width(text, menuPx)
	roundRect(img, image.Rect(x, 40, x+2, 56), 0, d.cfg.Accent)

	hint := "Enter: connect   Tab: show   Esc: cancel"
	if !validPassword(len(p.text)) {
		hint = "8 to 63 characters   Tab: show   Esc: cancel"
	}
	c := d.cfg.Text
	c.A = 0x90
	d.fonts.left(img, d.fonts.clip(hint, 11, w-2*pad), pad, 79, 11, c)
}

const (
	keyBackspace = 0xff08
	keyTab       = 0xff09
	keyReturn    = 0xff0d
	keyKPEnter   = 0xff8d
	keyKP0       = 0xffb0
)

// keysym translates a key press with the active layout, Shift, Caps Lock and Num Lock.
func (d *Dock) keysym(e xproto.KeyPressEvent) uint32 {
	r, err := xproto.GetKeyboardMapping(d.x.Conn, e.Detail, 1).Reply()
	if err != nil {
		return 0
	}
	at := func(i int) uint32 {
		if i < len(r.Keysyms) {
			return uint32(r.Keysyms[i])
		}
		return 0
	}
	base := 0
	if e.State>>13&3 == 1 && at(2) != 0 { // the core map only holds two layouts
		base = 2
	}
	shift := e.State&xproto.ModMaskShift != 0
	plain, upper := at(base), at(base+1)
	if upper >= keyKP0 && upper <= keyKP0+9 {
		shift = shift != (e.State&xproto.ModMask2 != 0)
	} else if plain >= 'a' && plain <= 'z' {
		shift = shift != (e.State&xproto.ModMaskLock != 0)
	}
	if shift && upper != 0 {
		return upper
	}
	return plain
}

func (d *Dock) promptKey(e xproto.KeyPressEvent) {
	p, k := d.menu.prompt, d.keysym(e)
	if k >= keyKP0 && k <= keyKP0+9 {
		k = '0' + k - keyKP0
	}
	switch {
	case k == keyBackspace:
		if len(p.text) > 0 {
			p.text = p.text[:len(p.text)-1]
		}
	case k == keyTab:
		p.show = !p.show
	case k == keyReturn || k == keyKPEnter:
		if validPassword(len(p.text)) {
			n, text := p.net, string(p.text)
			d.closeMenu()
			d.joinWifi(n, text)
		}
		return
	case e.State&xproto.ModMaskControl != 0:
		if e.Detail == 55 { // V, in any layout
			xproto.ConvertSelection(d.x.Conn, d.menuWin, d.x.atom("CLIPBOARD"),
				d.x.atom("UTF8_STRING"), d.x.atom("FRIDOCK_PASTE"), e.Time)
		}
		return
	case k >= ' ' && k <= '~':
		p.add(string(rune(k)))
	default:
		return
	}
	d.drawMenu()
}

// add appends printable ASCII, the only characters a WPA password can have.
func (p *Prompt) add(s string) {
	for _, r := range strings.TrimRight(s, "\r\n") {
		if r >= ' ' && r <= '~' && len(p.text) < 63 {
			p.text = append(p.text, byte(r))
		}
	}
}

func (d *Dock) paste() {
	p := d.menu.prompt
	if p == nil {
		return
	}
	p.add(string(d.x.prop(d.menuWin, "FRIDOCK_PASTE", 256)))
	xproto.DeleteProperty(d.x.Conn, d.menuWin, d.x.atom("FRIDOCK_PASTE"))
	d.drawMenu()
}
