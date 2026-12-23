package main

import (
	"bufio"
	"image"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/image/draw"
)

// App is the part of a .desktop file the dock needs.
type App struct {
	ID, Name, Icon, WMClass, Dir string
	Exec                         []string
	Terminal                     bool
}

func appDirs() []string {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home(), ".local/share")
	}
	sys := os.Getenv("XDG_DATA_DIRS")
	if sys == "" {
		sys = "/usr/local/share:/usr/share"
	}
	dirs := []string{filepath.Join(data, "applications")}
	for _, d := range filepath.SplitList(sys) {
		dirs = append(dirs, filepath.Join(d, "applications"))
	}
	return dirs
}

func readApp(path string) *App {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	a := &App{ID: strings.TrimSuffix(filepath.Base(path), ".desktop")}
	sc := bufio.NewScanner(f)
	in := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			in = line == "[Desktop Entry]"
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !in || !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "Name":
			a.Name = v
		case "Icon":
			a.Icon = v
		case "StartupWMClass":
			a.WMClass = v
		case "Path":
			a.Dir = v
		case "Terminal":
			a.Terminal = v == "true"
		case "Exec":
			a.Exec = splitExec(v)
		}
	}
	if len(a.Exec) == 0 {
		return nil
	}
	return a
}

// splitExec splits an Exec line into arguments and drops the %u-like field codes.
func splitExec(s string) (args []string) {
	var cur strings.Builder
	quoted, has := false, false
	flush := func() {
		if has {
			args = append(args, cur.String())
		}
		cur.Reset()
		has = false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			quoted, has = !quoted, true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			has = true
		case c == '%' && i+1 < len(s):
			i++
			if s[i] == '%' {
				cur.WriteByte('%')
				has = true
			}
		case c == ' ' && !quoted:
			flush()
		default:
			cur.WriteByte(c)
			has = true
		}
	}
	flush()
	return args
}

func findApp(name string) *App {
	if filepath.IsAbs(expand(name)) {
		return readApp(expand(name))
	}
	name = strings.TrimSuffix(name, ".desktop") + ".desktop"
	for _, d := range appDirs() {
		if a := readApp(filepath.Join(d, name)); a != nil {
			return a
		}
	}
	return nil
}

var envAssign = regexp.MustCompile(`^\w+=`)

func (a *App) binary() string {
	for _, x := range a.Exec {
		if x == "env" || envAssign.MatchString(x) {
			continue
		}
		return filepath.Base(x)
	}
	return ""
}

// score rates how well the app fits a window's WM_CLASS; 0 is no match.
func (a *App) score(instance, class string) int {
	for i, key := range []string{a.WMClass, a.ID, a.binary()} {
		if key != "" && (strings.EqualFold(key, class) || strings.EqualFold(key, instance)) {
			return 3 - i
		}
	}
	return 0
}

// findAppForWindow searches every installed .desktop file.
func findAppForWindow(instance, class string) (best *App) {
	top := 0
	for _, d := range appDirs() {
		files, _ := filepath.Glob(filepath.Join(d, "*.desktop"))
		for _, f := range files {
			if a := readApp(f); a != nil {
				if s := a.score(instance, class); s > top {
					best, top = a, s
				}
			}
		}
	}
	return best
}

func (a *App) launch() error {
	args := a.Exec
	if a.Terminal {
		args = append([]string{"x-terminal-emulator", "-e"}, args...)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = a.Dir
	if cmd.Dir == "" {
		cmd.Dir = home()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

var sizeDir = regexp.MustCompile(`/(\d+)x\d+/`)

// findIcon resolves an icon name to a PNG no smaller than size when possible.
func findIcon(name, theme string, size int) string {
	if name == "" {
		return ""
	}
	if filepath.IsAbs(name) {
		return name
	}
	name = strings.TrimSuffix(name, ".png")
	local := filepath.Join(home(), ".local/share/icons")
	user := filepath.Join(home(), ".icons")
	for _, d := range []string{filepath.Join(configDir(), "icons"), user, local} {
		if p := filepath.Join(d, name+".png"); exists(p) {
			return p
		}
	}
	for _, t := range []string{theme, "hicolor"} {
		best, bestSize := "", 0
		for _, root := range []string{user, local, "/usr/local/share/icons", "/usr/share/icons"} {
			files, _ := filepath.Glob(filepath.Join(root, t, "*x*", "*", name+".png"))
			for _, f := range files {
				m := sizeDir.FindStringSubmatch(f)
				if m == nil {
					continue
				}
				n, _ := strconv.Atoi(m[1])
				if best == "" || (bestSize < size && n > bestSize) || (n >= size && n < bestSize) {
					best, bestSize = f, n
				}
			}
		}
		if best != "" {
			return best
		}
	}
	if p := filepath.Join("/usr/share/pixmaps", name+".png"); exists(p) {
		return p
	}
	return ""
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func loadIcon(path string, size int) *image.RGBA {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil
	}
	return fit(src, size)
}

// fit scales src into a size x size square, keeping its aspect ratio.
func fit(src image.Image, size int) *image.RGBA {
	b := src.Bounds()
	if b.Empty() {
		return nil
	}
	w, h := size, size
	if b.Dx() > b.Dy() {
		h = max(1, size*b.Dy()/b.Dx())
	} else {
		w = max(1, size*b.Dx()/b.Dy())
	}
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	at := image.Rect((size-w)/2, (size-h)/2, (size-w)/2+w, (size-h)/2+h)
	draw.CatmullRom.Scale(dst, at, src, b, draw.Src, nil)
	return dst
}
