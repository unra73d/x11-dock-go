package main

import (
	"image"
	"slices"
)

// smallCell is the size of a tray cell: two of them fill the dock's thickness.
func (d *Dock) smallCell() int { return d.thickness() / 2 }

func (d *Dock) smallIcon() int { return d.cfg.IconSize * 11 / 24 }

// inTray reports whether it belongs to the group of small icons at the end of the dock.
func (d *Dock) inTray(it *Item) bool { return d.cfg.Tray && (it.tray != nil || it.widget != "") }

// layout is where everything goes along the dock.
type layout struct {
	slots []image.Rectangle // one per item
	tray  int               // where the tray starts, or -1
}

// trayLines groups the tray items by two: programs first, then the widgets.
// The clock is last and has a line of its own.
func (d *Dock) trayLines() (lines [][]int) {
	var apps, widgets, clock []int
	for i, it := range d.items {
		if d.inTray(it) {
			switch {
			case it.tray != nil:
				apps = append(apps, i)
			case it.widget == "clock":
				clock = append(clock, i)
			default:
				widgets = append(widgets, i)
			}
		}
	}
	for _, group := range [][]int{apps, widgets} {
		lines = slices.AppendSeq(lines, slices.Chunk(group, 2))
	}
	return slices.AppendSeq(lines, slices.Chunk(clock, 1))
}

// lineLen is the size of a tray line along the dock. In a horizontal dock the clock is a full square.
func (d *Dock) lineLen(line []int) int {
	if !d.vertical() && d.items[line[0]].widget == "clock" {
		return d.thickness()
	}
	return d.smallCell()
}

func (d *Dock) trayLen(lines [][]int) (n int) {
	if len(lines) == 0 {
		return 0
	}
	for _, l := range lines {
		n += d.lineLen(l)
	}
	return n + 2*d.trayPad()
}

func (d *Dock) trayPad() int { return d.cfg.IconSize / 6 }

// wantLen is the length of a dock that does not fill the edge.
func (d *Dock) wantLen() int {
	lines, n := d.trayLines(), 0
	for _, l := range lines {
		n += len(l)
	}
	return d.cell()*(len(d.items)-n) + d.cfg.IconSize/3 + d.trayLen(lines)
}

func (d *Dock) layout() layout {
	long, thick := d.w, d.h
	if d.vertical() {
		long, thick = d.h, d.w
	}
	rect := func(at, n, across, width int) image.Rectangle {
		if d.vertical() {
			return image.Rect(across, at, across+width, at+n)
		}
		return image.Rect(at, across, at+n, across+width)
	}
	lay := layout{slots: make([]image.Rectangle, len(d.items)), tray: -1}
	lines := d.trayLines()
	full := d.trayLen(lines)
	tray := min(full, long/2) // shrink when there are too many icons

	n := len(d.items)
	for _, l := range lines {
		n -= len(l)
	}
	room := long - tray
	cell := min(d.cell(), room/max(1, n))
	at := (room - cell*n) / 2
	if d.cfg.Fill { // centered on the edge unless the tray is in the way
		at = min((long-cell*n)/2, room-cell*n)
	}
	for i, it := range d.items {
		if !d.inTray(it) {
			lay.slots[i] = rect(at, cell, 0, thick)
			at += cell
		}
	}
	if len(lines) == 0 {
		return lay
	}
	lay.tray = room
	pos := d.trayPad()
	for _, l := range lines {
		a, b := room+pos*tray/full, room+(pos+d.lineLen(l))*tray/full
		pos += d.lineLen(l)
		if d.items[l[0]].widget == "clock" {
			lay.slots[l[0]] = rect(a, b-a, 0, thick)
			continue
		}
		w := thick / 2
		off := (thick - w*len(l)) / 2
		for k, i := range l {
			lay.slots[i] = rect(a, b-a, off+k*w, w)
		}
	}
	return lay
}
