package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// settingsVersion is the schema of the settings file.
const settingsVersion = 3

// scenePreset stores a user-customized brightness and warmth preset.
type scenePreset struct {
	Brightness     float64 `json:"brightness"`
	Warmth         float64 `json:"warmth"`
	KeepBrightness bool    `json:"keepBrightness,omitempty"`
}

// displaySettings holds per-monitor state so multi-display setups keep
// independent dimming, host port designation, and cached LAN host.
type displaySettings struct {
	SoftBrightness float64 `json:"softBrightness"`
	Warmth         float64 `json:"warmth"`
	NetworkHost    string  `json:"networkHost,omitempty"`
	LastInput      int     `json:"lastInput,omitempty"`
	HostInput      int     `json:"hostInput,omitempty"`
}

// settings are the choices kept between launches, in a JSON file.
type settings struct {
	Version         int                        `json:"version"`
	SoftBrightness  float64                    `json:"softBrightness"` // gamma %, 0...100
	Warmth          float64                    `json:"warmth"`         // 0...100
	Theme           string                     `json:"theme"`          // "system", "light" or "dark"
	Language        string                     `json:"language,omitempty"`
	SelectedMonitor string                     `json:"selectedMonitor,omitempty"`
	NetworkHost     string                     `json:"networkHost"` // the display found last time
	LastInput       int                        `json:"lastInput"`   // the input the user picked
	HostInput       int                        `json:"hostInput"`   // designated host connection port
	Scenes          []scenePreset              `json:"scenes,omitempty"`
	Displays        map[string]displaySettings `json:"displays,omitempty"`
	LaunchedBefore  bool                       `json:"launchedBefore"`
	path            string
}

// dataDir is where MonitorBar keeps its files.
func dataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("MonitorBar-%d", os.Getuid()))
	}
	return filepath.Join(dir, "MonitorBar")
}

func loadSettings() *settings {
	s := &settings{
		Version:        settingsVersion,
		SoftBrightness: 100,
		Theme:          themeSystem,
		Language:       langSystem,
		path:           filepath.Join(dataDir(), "settings.json"),
	}
	if data, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(data, s)
	}
	s.normalize()
	return s
}

func (s *settings) normalize() {
	s.Version = settingsVersion
	switch s.Theme {
	case themeSystem, themeLight, themeDark:
	default:
		s.Theme = themeSystem
	}
	switch s.Language {
	case langSystem, langZH, langEN:
	default:
		s.Language = langSystem
	}
	s.SoftBrightness = max(0, min(s.SoftBrightness, 100))
	s.Warmth = max(0, min(s.Warmth, 100))
	if s.LastInput < 0 || s.LastInput > 0xFFFF {
		s.LastInput = 0
	}
	if s.HostInput < 0 || s.HostInput > 0xFFFF {
		s.HostInput = 0
	}
	if len(s.Scenes) > 0 && len(s.Scenes) != len(defaultScenes) {
		s.Scenes = nil
	}
	for i := range s.Scenes {
		s.Scenes[i].Brightness = max(0, min(s.Scenes[i].Brightness, 100))
		s.Scenes[i].Warmth = max(0, min(s.Scenes[i].Warmth, 100))
	}
	for k, d := range s.Displays {
		d.SoftBrightness = max(0, min(d.SoftBrightness, 100))
		d.Warmth = max(0, min(d.Warmth, 100))
		if d.LastInput < 0 || d.LastInput > 0xFFFF {
			d.LastInput = 0
		}
		if d.HostInput < 0 || d.HostInput > 0xFFFF {
			d.HostInput = 0
		}
		s.Displays[k] = d
	}
}

// syncToDisplay snapshots the active top-level fields under key.
func (s *settings) syncToDisplay(key string) {
	if s == nil || key == "" {
		return
	}
	if s.Displays == nil {
		s.Displays = map[string]displaySettings{}
	}
	s.Displays[key] = displaySettings{
		SoftBrightness: s.SoftBrightness,
		Warmth:         s.Warmth,
		NetworkHost:    s.NetworkHost,
		LastInput:      s.LastInput,
		HostInput:      s.HostInput,
	}
}

// loadForDisplay loads saved per-display fields for key, or initializes a
// clean profile when switching to a newly discovered secondary display.
func (s *settings) loadForDisplay(key string) {
	if s == nil || key == "" {
		return
	}
	if d, ok := s.Displays[key]; ok {
		s.SoftBrightness = d.SoftBrightness
		s.Warmth = d.Warmth
		if d.NetworkHost != "" || len(s.Displays) > 1 {
			s.NetworkHost = d.NetworkHost
		}
		s.LastInput = d.LastInput
		s.HostInput = d.HostInput
		return
	}
	if len(s.Displays) > 0 {
		// Secondary monitor not seen before: start neutral rather than
		// inheriting another monitor's LAN IP or host cable port.
		s.SoftBrightness = 100
		s.Warmth = 0
		s.NetworkHost = ""
		s.LastInput = 0
		s.HostInput = 0
	}
	s.syncToDisplay(key)
}

func (s *settings) save() error {
	if s.path == "" {
		return nil
	}
	s.Version = settingsVersion
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".settings-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}
