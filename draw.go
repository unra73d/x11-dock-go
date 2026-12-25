package main

import (
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Fonts reads glyphs from the file on demand, so the font is never held in memory.
type Fonts struct {
	font  *opentype.Font
	faces map[int]font.Face
}

// openFonts opens the given file, or else a system font in bold or regular weight.
func openFonts(path string, bold bool) *Fonts {
	fs := &Fonts{faces: map[int]font.Face{}}
	paths := []string{path}
	names := []string{"noto/NotoSans-Regular", "dejavu/DejaVuSans", "liberation*/LiberationSans-Regular", "*/*Sans*Regular", "*/*"}
	if bold {
		names = []string{"noto/NotoSans-Bold", "noto/NotoSans-SemiCondensedBold",
			"dejavu/DejaVuSans-Bold", "liberation*/LiberationSans-Bold", "*/*Sans*Bold", "*/*"}
	}
	for _, p := range names {
		m, _ := filepath.Glob("/usr/share/fonts/truetype/" + p + ".ttf")
		paths = append(paths, m...)
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		if fs.font, err = opentype.ParseReaderAt(f); err == nil {
			break
		}
		f.Close()
	}
	return fs
}

func (fs *Fonts) face(px int) font.Face {
	if fs.font == nil {
		return nil
	}
	f := fs.faces[px]
	if f == nil {
		f, _ = opentype.NewFace(fs.font, &opentype.FaceOptions{Size: float64(px), DPI: 72, Hinting: font.HintingFull})
		fs.faces[px] = f
	}
	return f
}

func (fs *Fonts) width(s string, px int) int {
	if f := fs.face(px); f != nil {
		return font.MeasureString(f, s).Ceil()
	}
	return 0
}

// clip shortens s with an ellipsis until it fits maxW.
func (fs *Fonts) clip(s string, px, maxW int) string {
	if fs.width(s, px) <= maxW {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && fs.width(string(r)+"…", px) > maxW {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

// center draws s with its middle at (cx, cy); px is lowered until it fits maxW.
func (fs *Fonts) center(dst *image.RGBA, s string, cx, cy, px, maxW int, c color.Color) {
	for px > 7 && fs.width(s, px) > maxW {
		px--
	}
	fs.left(dst, s, cx-fs.width(s, px)/2, cy, px, c)
}

// left draws s starting at x, with its capitals centered on cy.
func (fs *Fonts) left(dst *image.RGBA, s string, x, cy, px int, c color.Color) {
	f := fs.face(px)
	if f == nil {
		return
	}
	caps, _ := font.BoundString(f, "H")
	d := font.Drawer{Dst: dst, Src: image.NewUniform(c), Face: f}
	d.Dot = fixed.P(x, cy-caps.Min.Y.Round()/2)
	d.DrawString(s)
}

// roundRect fills an antialiased rounded rectangle.
func roundRect(dst *image.RGBA, r image.Rectangle, rad float64, c color.NRGBA) {
	rad = math.Min(rad, float64(min(r.Dx(), r.Dy()))/2)
	cx, cy := float64(r.Min.X+r.Max.X)/2, float64(r.Min.Y+r.Max.Y)/2
	hw, hh := float64(r.Dx())/2-rad, float64(r.Dy())/2-rad
	in := r.Intersect(dst.Rect)
	for y := in.Min.Y; y < in.Max.Y; y++ {
		for x := in.Min.X; x < in.Max.X; x++ {
			dx := math.Max(math.Abs(float64(x)+.5-cx)-hw, 0)
			dy := math.Max(math.Abs(float64(y)+.5-cy)-hh, 0)
			cov := rad + .5 - math.Hypot(dx, dy)
			if rad == 0 {
				cov = 1
			}
			if cov <= 0 {
				continue
			}
			blend(dst, x, y, c, math.Min(cov, 1))
		}
	}
}

func blend(dst *image.RGBA, x, y int, c color.NRGBA, cov float64) {
	a := float64(c.A) / 255 * cov
	p := dst.Pix[dst.PixOffset(x, y):]
	for i, v := range [4]uint8{c.R, c.G, c.B, 255} {
		p[i] = uint8(float64(v)*a + float64(p[i])*(1-a) + .5)
	}
}

func drawIcon(dst *image.RGBA, icon *image.RGBA, at image.Rectangle) {
	if at.Dx() == icon.Rect.Dx() {
		draw.Draw(dst, at, icon, image.Point{}, draw.Over)
	} else {
		draw.ApproxBiLinear.Scale(dst, at, icon, icon.Rect, draw.Over, nil)
	}
}

// letterIcon stands in for an app that has no usable PNG icon.
func letterIcon(fs *Fonts, name string, size int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	h := uint32(2166136261)
	for _, b := range []byte(name) {
		h = (h ^ uint32(b)) * 16777619
	}
	bg := color.NRGBA{uint8(60 + h%110), uint8(60 + h>>8%110), uint8(60 + h>>16%110), 255}
	roundRect(img, img.Rect.Inset(size/12), float64(size)/5, bg)
	for _, r := range name {
		fs.center(img, string(r), size/2, size/2, size/2, size, color.White)
		break
	}
	return img
}

// fan draws the Wi-Fi sign: a dot at (cx, cy) with three arcs above it.
func fan(dst *image.RGBA, cx, cy, size float64, c color.NRGBA) {
	half := size * .045
	for y := int(cy - size*.7); y < int(cy+size*.1); y++ {
		for x := int(cx - size/2); x < int(cx+size/2); x++ {
			dx, dy := float64(x)+.5-cx, cy-float64(y)-.5
			dist := math.Hypot(dx, dy)
			cov := size*.065 + .5 - dist
			for i := 1.; i <= 3; i++ {
				edge := (dy-math.Abs(dx))*math.Sqrt2/2 + half + .5 // arcs span 90 degrees
				cov = math.Max(cov, math.Min(half+.5-math.Abs(dist-size*.18*i), edge))
			}
			if cov > 0 && (image.Point{X: x, Y: y}).In(dst.Rect) {
				blend(dst, x, y, c, math.Min(cov, 1))
			}
		}
	}
}

// slash draws a diagonal line across r.
func slash(dst *image.RGBA, r image.Rectangle, width float64, c color.NRGBA) {
	in := r.Inset(r.Dx() / 5)
	for y := in.Min.Y; y < in.Max.Y; y++ {
		for x := in.Min.X; x < in.Max.X; x++ {
			d := math.Abs(float64(x-in.Min.X)-float64(y-in.Min.Y)) / math.Sqrt2
			if cov := width/2 + .5 - d; cov > 0 && (image.Point{X: x, Y: y}).In(dst.Rect) {
				blend(dst, x, y, c, math.Min(cov, 1))
			}
		}
	}
}
