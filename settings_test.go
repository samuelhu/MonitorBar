package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsWritesSchemaVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s := &settings{SoftBrightness: 80, Warmth: 10, path: path}
	s.normalize()
	if s.Version != settingsVersion {
		t.Fatalf("normalize set version %d, want %d", s.Version, settingsVersion)
	}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Version != settingsVersion {
		t.Fatalf("saved version %d, want %d", raw.Version, settingsVersion)
	}
}

func TestSettingsNormalizeUpgradesVersion(t *testing.T) {
	s := &settings{}
	s.normalize()
	if s.Version != settingsVersion {
		t.Fatalf("version %d not upgraded to %d", s.Version, settingsVersion)
	}
}

func TestSettingsThemePreference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s := &settings{Theme: "sepia", path: path}
	s.normalize()
	if s.Theme != themeSystem {
		t.Fatalf("invalid theme normalized to %q, want %q", s.Theme, themeSystem)
	}
	s.Theme = themeDark
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Theme string `json:"theme"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Theme != themeDark {
		t.Fatalf("saved theme %q, want %q", raw.Theme, themeDark)
	}
}

func TestSettingsLanguageAndScenePresets(t *testing.T) {
	s := &settings{
		Language: "fr",
		Scenes:   []scenePreset{{Brightness: 120, Warmth: -10}}, // wrong count -> cleared
	}
	s.normalize()
	if s.Language != langSystem {
		t.Fatalf("invalid language normalized to %q, want %q", s.Language, langSystem)
	}
	if s.Scenes != nil {
		t.Fatalf("partial scene array should reset to nil, got %+v", s.Scenes)
	}

	s.Language = langEN
	s.Scenes = []scenePreset{
		{Brightness: 120, Warmth: -5},
		{Brightness: 55, Warmth: 30},
		{Brightness: 80, Warmth: 0, KeepBrightness: true},
	}
	s.normalize()
	if s.Language != langEN {
		t.Fatalf("valid language %q overwritten", s.Language)
	}
	if s.Scenes[0].Brightness != 100 || s.Scenes[0].Warmth != 0 {
		t.Fatalf("scene[0] not clamped to [0..100]: %+v", s.Scenes[0])
	}
}

func TestPerDisplaySettingsIsolation(t *testing.T) {
	s := &settings{
		SoftBrightness: 60,
		Warmth:         20,
		NetworkHost:    "192.168.1.55",
		HostInput:      24,
	}
	s.syncToDisplay("mon-1")

	// Switching to an unseen second display starts neutral without leaking mon-1's LAN IP/port.
	s.loadForDisplay("mon-2")
	if s.SoftBrightness != 100 || s.Warmth != 0 || s.NetworkHost != "" || s.HostInput != 0 {
		t.Fatalf("unseen mon-2 inherited mon-1 settings: %+v", s)
	}
	s.SoftBrightness = 75
	s.syncToDisplay("mon-2")

	// Switching back to mon-1 restores mon-1's profile intact.
	s.loadForDisplay("mon-1")
	if s.SoftBrightness != 60 || s.Warmth != 20 || s.NetworkHost != "192.168.1.55" || s.HostInput != 24 {
		t.Fatalf("mon-1 settings not restored: %+v", s)
	}
}
