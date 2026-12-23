// Fridock is a small auto-hiding X11 dock that needs no system libraries.
package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"

	"github.com/jezek/xgb"
)

func main() {
	path := flag.String("config", filepath.Join(configDir(), "config"), "config file")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("fridock: ")

	// The dock sleeps nearly all the time: trade a little CPU for memory.
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(25)

	cfg, err := loadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	d, err := newDock(cfg, *path)
	if err != nil {
		log.Fatal(err)
	}

	events := make(chan xgb.Event)
	go func() {
		for {
			ev, xerr := d.x.WaitForEvent()
			if ev == nil && xerr == nil {
				close(events)
				return
			}
			if ev != nil { // errors are about windows that have just closed
				events <- ev
			}
		}
	}()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				log.Fatal("lost the X connection")
			}
			d.handle(ev)
		case done := <-d.posts:
			done()
		case <-d.wifiT.C:
			d.pollWifi()
		case <-d.volumeT.C:
			d.pollVolume()
		case <-d.showT.C:
			d.show()
		case <-d.hideT.C:
			if d.menu == nil && !d.pointerInside() {
				d.hide()
			}
		case <-d.tickT.C:
			if d.shown {
				d.redraw()
				d.schedule()
			}
		case <-hup:
			cfg, err := loadConfig(d.path)
			if err != nil {
				log.Print("config not reloaded: ", err)
				continue
			}
			d.hide()
			d.cfg = cfg
			d.apply()
		}
	}
}
