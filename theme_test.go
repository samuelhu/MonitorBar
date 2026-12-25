package main

import (
	"testing"

	"github.com/egoist/mygo"
)

// The saved appearance choices map to mygo's sources, and unknown values
// fall back to following the system.
func TestThemeSourceMapping(t *testing.T) {
	for pref, want := range map[string]mygo.ThemeSource{
		themeSystem: mygo.ThemeSystem,
		themeLight:  mygo.ThemeLight,
		themeDark:   mygo.ThemeDark,
		"":          mygo.ThemeSystem,
		"sepia":     mygo.ThemeSystem,
	} {
		if got := themeSource(pref); got != want {
			t.Errorf("themeSource(%q) = %q, want %q", pref, got, want)
		}
	}
}
