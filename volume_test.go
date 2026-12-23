package main

import "testing"

func TestParseVolume(t *testing.T) {
	for in, want := range map[string]volumeLevel{
		"Volume: 0.40\n":         {40, false, true},
		"Volume: 0.29 [MUTED]\n": {29, true, true},
		"Volume: 1.20\n":         {120, false, true},
		"":                       {},
		"Volume: x":              {},
	} {
		if got := parseVolume(in); got != want {
			t.Errorf("parseVolume(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestVolumeArg(t *testing.T) {
	for in, want := range map[int]string{1: "5%+", 3: "15%+", -2: "10%-"} {
		if got := volumeArg(in); got != want {
			t.Errorf("volumeArg(%d) = %q, want %q", in, got, want)
		}
	}
}
