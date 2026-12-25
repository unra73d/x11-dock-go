package main

import (
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSplitExec(t *testing.T) {
	for in, want := range map[string][]string{
		"firefox %u":                     {"firefox"},
		`"/opt/My App/run" --x "a b" %F`: {"/opt/My App/run", "--x", "a b"},
		`sh -c "echo \"hi\" 100%%"`:      {"sh", "-c", `echo "hi" 100%`},
		`app ""`:                         {"app", ""},
	} {
		if got := splitExec(in); !slices.Equal(got, want) {
			t.Errorf("splitExec(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScore(t *testing.T) {
	a := &App{ID: "org.x.Files", WMClass: "Files", Exec: []string{"env", "A=1", "/usr/bin/files-bin"}}
	for class, want := range map[string]int{"files": 3, "org.x.files": 2, "Files-bin": 1, "other": 0, "": 0} {
		if got := a.score("", class); got != want {
			t.Errorf("score(%q) = %d, want %d", class, got, want)
		}
	}
}

func TestConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	load := func(s string) (*Config, error) {
		os.WriteFile(p, []byte(s), 0o600)
		return loadConfig(p)
	}
	c, err := load("# comment\nposition = bottom\nbackground = #01020380\nitem = a\nitem = clock\nicon.a = /x.png\nmenu.a = Two words | echo a | cat\nmenu.a = B | b=1\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Position != "bottom" || c.Background != (color.NRGBA{1, 2, 3, 0x80}) ||
		!slices.Equal(c.Items, []string{"a", "clock"}) || c.Icons["a"] != "/x.png" ||
		!slices.Equal(c.Menu["a"], []Command{{"Two words", "echo a | cat"}, {"B", "b=1"}}) {
		t.Errorf("wrong config: %+v", c)
	}
	for _, bad := range []string{"nope = 1", "position = up", "icon_size = 5", "text = red", "hide_delay = -1", "junk", "tray = maybe", "menu.a = x", "menu.a = | x"} {
		if _, err := load(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestExampleConfig(t *testing.T) {
	if _, err := loadConfig("config.example"); err != nil {
		t.Fatal(err)
	}
}
