package main

import (
	"image"
	"image/color"
	"math"
	"time"
)

// The tray widgets are drawn as thin icons of one size, so that they look alike.

// shape fills the part of r where inside is true. The coordinates run from 0 to 1.
func shape(dst *image.RGBA, r image.Rectangle, c color.NRGBA, inside func(x, y float64) bool) {
	const n = 4 // samples per pixel side
	in := r.Intersect(dst.Rect)
	for py := in.Min.Y; py < in.Max.Y; py++ {
		for px := in.Min.X; px < in.Max.X; px++ {
			hits := 0
			for i := range n * n {
				x := (float64(px-r.Min.X) + (float64(i%n)+.5)/n) / float64(r.Dx())
				y := (float64(py-r.Min.Y) + (float64(i/n)+.5)/n) / float64(r.Dy())
				if inside(x, y) {
					hits++
				}
			}
			if hits > 0 {
				blend(dst, px, py, c, float64(hits)/(n*n))
			}
		}
	}
}

// inRound reports whether a point is inside a rounded rectangle.
func inRound(x, y, x0, y0, x1, y1, rad float64) bool {
	dx := math.Max(math.Abs(x-(x0+x1)/2)-(x1-x0)/2+rad, 0)
	dy := math.Max(math.Abs(y-(y0+y1)/2)-(y1-y0)/2+rad, 0)
	return math.Hypot(dx, dy) <= rad
}

const stroke = .07

func faded(c color.NRGBA) color.NRGBA {
	c.A = uint8(int(c.A) * 2 / 5)
	return c
}

// crossed draws a diagonal line over an icon that is switched off.
func crossed(dst *image.RGBA, r image.Rectangle, c color.NRGBA) {
	shape(dst, r, c, func(x, y float64) bool {
		return x > .14 && x < .86 && math.Abs(x-y)/math.Sqrt2 < stroke/2
	})
}

func (d *Dock) trayBattery(img *image.RGBA, r image.Rectangle) {
	pct, charging, ok := battery()
	col := d.cfg.Text
	if !ok {
		col = faded(col)
	}
	shape(img, r, col, func(x, y float64) bool {
		ring := inRound(x, y, .02, .25, .88, .75, .12) && !inRound(x, y, .02+stroke, .25+stroke, .88-stroke, .75-stroke, .06)
		return ring || inRound(x, y, .91, .40, .98, .60, .03)
	})
	if !ok {
		return
	}
	switch {
	case charging:
		col = color.NRGBA{0x5f, 0xc9, 0x76, 0xff}
	case pct <= 15:
		col = color.NRGBA{0xff, 0x6b, 0x6b, 0xff}
	}
	const x0, x1 = .02 + 2*stroke, .88 - 2*stroke
	end := x0 + (x1-x0)*float64(max(pct, 5))/100
	shape(img, r, col, func(x, y float64) bool { return x >= x0 && x <= end && y >= .25+2*stroke && y <= .75-2*stroke })
}

func (d *Dock) trayWifi(img *image.RGBA, r image.Rectangle) {
	look := d.wifiLook()
	col := d.cfg.Text
	switch {
	case d.wifi.busy != "" && look.on:
		col = d.cfg.Accent
	case !look.on || !look.connected:
		col = faded(col)
	}
	shape(img, r, col, func(x, y float64) bool {
		dx, dy := x-.5, .84-y
		dist := math.Hypot(dx, dy)
		if dist < .075 {
			return true
		}
		if dy < math.Abs(dx) { // arcs span 90 degrees
			return false
		}
		for _, rad := range []float64{.25, .45, .65} {
			if math.Abs(dist-rad) < stroke/2 {
				return true
			}
		}
		return false
	})
	if !look.on {
		crossed(img, r, d.cfg.Text)
	}
	if d.wifi.err != "" {
		shape(img, r, color.NRGBA{0xff, 0x6b, 0x6b, 0xff}, func(x, y float64) bool { return math.Hypot(x-.84, y-.80) < .13 })
	}
}

// trayVolume draws a speaker with more waves for a higher volume.
func (d *Dock) trayVolume(img *image.RGBA, r image.Rectangle) {
	v, col := d.volume.volumeLevel, d.cfg.Text
	off := v.muted || !v.ok
	if off {
		col = faded(col)
	}
	waves := 0
	if !off {
		waves = min(3, (v.percent+32)/33)
	}
	shape(img, r, col, func(x, y float64) bool {
		dy := math.Abs(y - .5)
		if x >= .02 && x < .20 {
			return dy < .13
		}
		if x >= .20 && x < .42 {
			return dy < .13+(x-.20)
		}
		dx := x - .40
		if dx < dy {
			return false
		}
		dist := math.Hypot(dx, dy)
		for i := range waves {
			if math.Abs(dist-(.20+.17*float64(i))) < stroke/2 {
				return true
			}
		}
		return false
	})
	if off {
		crossed(img, r, d.cfg.Text)
	}
}

func (d *Dock) trayKeyboard(img *image.RGBA, r image.Rectangle) {
	d.thin.center(img, d.layoutName(), (r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2, r.Dx()*64/100, r.Dx()+4, d.cfg.Text)
}

func (d *Dock) trayClock(img *image.RGBA, r image.Rectangle) {
	now, h, cx := time.Now(), d.smallCell(), (r.Min.X+r.Max.X)/2
	top := (r.Min.Y+r.Max.Y)/2 - h/2
	d.thin.center(img, now.Format("15:04"), cx, top+h*30/100, h*54/100, r.Dx(), d.cfg.Text)
	d.thin.center(img, now.Format("02.01"), cx, top+h*78/100, h*38/100, r.Dx(), d.cfg.Text)
}

// shade makes the background less transparent from the given position to the end
// of the dock, with a gradient before it, so that the small icons are readable.
func (d *Dock) shade(img *image.RGBA, from int) {
	const target = 0xf0
	have := float64(d.cfg.Background.A)
	if have == 0 || have >= target {
		return
	}
	ramp := float64(d.cfg.IconSize) * 3 / 2
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			at := x
			if d.vertical() {
				at = y
			}
			t := math.Min(1, (float64(at-from)+ramp)/ramp)
			if t <= 0 {
				continue
			}
			t = t * t * (3 - 2*t)
			f := (have + (target-have)*t) / have
			p := img.Pix[img.PixOffset(x, y):]
			for i := range 4 {
				p[i] = uint8(math.Min(255, float64(p[i])*f+.5))
			}
		}
	}
}
