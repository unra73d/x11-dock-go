package main

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	volumeStep = 5 // percent per wheel step
	volumeSink = "@DEFAULT_AUDIO_SINK@"
)

type volumeLevel struct {
	percent   int
	muted, ok bool
}

// volumeState is what the main loop knows; only the main loop touches it.
type volumeState struct {
	volumeLevel
	busy   bool // wpctl is running
	steps  int  // wheel steps that are not applied yet
	toggle bool // a mute click that is not applied yet
}

func wpctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "wpctl", args...)
	c.Env = append(os.Environ(), "LC_ALL=C")
	out, err := c.Output()
	return string(out), err
}

func (v volumeLevel) describe() string {
	switch {
	case !v.ok:
		return "Volume: no answer from wpctl"
	case v.muted:
		return fmt.Sprintf("Volume %d%%, muted", v.percent)
	}
	return fmt.Sprintf("Volume %d%%", v.percent)
}

// parseVolume reads the output of "wpctl get-volume", such as "Volume: 0.40 [MUTED]".
func parseVolume(s string) (v volumeLevel) {
	f := strings.Fields(s)
	if len(f) < 2 || f[0] != "Volume:" {
		return v
	}
	n, err := strconv.ParseFloat(f[1], 64)
	if err != nil {
		return v
	}
	return volumeLevel{int(math.Round(n * 100)), len(f) > 2 && f[2] == "[MUTED]", true}
}

// volumeArg is the relative change that wpctl expects, such as "5%+".
func volumeArg(steps int) string {
	if steps < 0 {
		return fmt.Sprintf("%d%%-", -steps*volumeStep)
	}
	return fmt.Sprintf("%d%%+", steps*volumeStep)
}

// syncVolume applies the pending changes and reads the level back.
// Only one runs at a time, so fast scrolling adds up instead of starting many processes.
func (d *Dock) syncVolume() {
	if d.volume.busy || !d.hasWidget("volume") {
		return
	}
	steps, toggle := d.volume.steps, d.volume.toggle
	d.volume.busy, d.volume.steps, d.volume.toggle = true, 0, false
	d.background(func() func() {
		if toggle {
			wpctl("set-mute", volumeSink, "toggle")
		}
		if steps != 0 {
			wpctl("set-volume", "-l", "1.0", volumeSink, volumeArg(steps))
		}
		out, _ := wpctl("get-volume", volumeSink)
		now := parseVolume(out)
		return func() {
			d.volume.busy = false
			if now != d.volume.volumeLevel {
				d.volume.volumeLevel = now
				d.redraw()
				if d.hover >= 0 && d.items[d.hover].widget == "volume" && d.cfg.Tooltips && d.menu == nil {
					d.showTip(now.describe(), d.hover)
				}
			}
			if d.volume.steps != 0 || d.volume.toggle {
				d.syncVolume()
			}
		}
	})
}

// pollVolume notices changes made elsewhere, and runs only while the dock is visible.
func (d *Dock) pollVolume() {
	if d.shown && d.hasWidget("volume") {
		d.syncVolume()
		d.volumeT.Reset(time.Second)
	}
}

func (d *Dock) clickVolume(button byte) {
	switch button {
	case 1:
		d.volume.toggle = !d.volume.toggle
	case 4: // wheel up
		d.volume.steps--
	case 5: // wheel down
		d.volume.steps++
	default:
		return
	}
	d.syncVolume()
}

func (d *Dock) drawVolume(img *image.RGBA, r image.Rectangle) {
	s, col, text := r.Dx(), d.cfg.Text, "?"
	if d.volume.ok {
		text = strconv.Itoa(d.volume.percent) + "%"
	}
	if d.volume.muted || !d.volume.ok {
		col.A = uint8(int(col.A) * 2 / 5)
	}
	d.fonts.center(img, text, r.Min.X+s/2, r.Min.Y+s/2, s*42/100, s, col)
	if d.volume.muted {
		slash(img, r, float64(s)*.05, d.cfg.Text)
	}
}
