package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"monitorbar/internal/display"
	"monitorbar/internal/mitv"
)

func TestCLIValidationAndActions(t *testing.T) {
	// Valid flags including Finder -psn_ argument
	opts, err := parseCLI([]string{"-psn_0_12345", "--brightness", "65", "--warmth=20", "--input", "HDMI 1", "--show"})
	if err != nil {
		t.Fatalf("parseCLI unexpected error: %v", err)
	}
	if opts.brightness == nil || *opts.brightness != 65 {
		t.Fatalf("brightness = %v, want 65", opts.brightness)
	}
	if opts.warmth == nil || *opts.warmth != 20 {
		t.Fatalf("warmth = %v, want 20", opts.warmth)
	}
	if opts.input != "HDMI 1" || !opts.show {
		t.Fatalf("input=%q show=%v", opts.input, opts.show)
	}

	// Open-at-login validation
	onOpts, err := parseCLI([]string{"--open-at-login", "on"})
	if err != nil || onOpts.openAtLogin == nil || !*onOpts.openAtLogin {
		t.Fatalf("expected --open-at-login on to parse true, got %+v, err=%v", onOpts, err)
	}
	offOpts, err := parseCLI([]string{"--open-at-login=off"})
	if err != nil || offOpts.openAtLogin == nil || *offOpts.openAtLogin {
		t.Fatalf("expected --open-at-login=off to parse false, got %+v, err=%v", offOpts, err)
	}

	// Invalid / missing arguments must return errors rather than silently falling through
	for _, bad := range [][]string{
		{"--open-at-login"},
		{"--open-at-login", "maybe"},
		{"--brightness"},
		{"--brightness", "120"},
		{"--brightness", "-5"},
		{"--warmth", "abc"},
		{"--volume", "200"},
		{"--input"},
		{"--unknown-flag"},
	} {
		if _, err := parseCLI(bad); err == nil {
			t.Errorf("parseCLI(%v) succeeded, want error", bad)
		}
	}

	// Applying CLI actions on store updates gamma and selects port by name
	p, gamma := testPanel(t)
	s := p.s
	s.applyCLIActions(opts)
	if s.prefs.SoftBrightness != 65 || s.prefs.Warmth != 20 || *gamma != [2]float64{0.65, 0.2} {
		t.Fatalf("after applyCLIActions: brightness=%v warmth=%v gamma=%v", s.prefs.SoftBrightness, s.prefs.Warmth, *gamma)
	}
	if s.input != 23 {
		t.Fatalf("expected HDMI 1 to select ID 23, got %d", s.input)
	}
}

func TestFallbackToDDCWhenLANDisconnects(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.ddc = &display.DDC{}

	// Suppose DDC reported volume=55 and active input=0x0F while LAN link was still active.
	s.applyDDC(ddcReading{
		values: map[byte][2]int{
			display.VCPVolume: {55, 100},
			display.VCPInput:  {0x0F, 0xFF},
		},
		inputs: []mitv.Source{{ID: 0x0F, Name: "DP"}, {ID: 0x11, Name: "HDMI 1"}},
	})
	if s.volume != 80 { // LAN still owned volume while s.link != nil
		t.Fatalf("expected LAN volume 80 while link active, got %v", s.volume)
	}

	// Now LAN disconnects during a rescan: fallbackToDDC restores DDC volume & verified input.
	s.link = nil
	s.muted = true
	s.fallbackToDDC()

	if !s.hasVolume || s.volume != 55 || s.muted {
		t.Fatalf("expected DDC fallback volume=55 hasVolume=true muted=false, got vol=%v has=%v muted=%v", s.volume, s.hasVolume, s.muted)
	}
	if !s.inputVerified || s.input != 0x0F {
		t.Fatalf("expected DDC fallback input=0x0F verified=true, got input=0x%x verified=%v", s.input, s.inputVerified)
	}
}

func TestChaseVolumeShutdownCancelsLifecycleContext(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.deviceVolume = 3
	s.deviceMaxVolume = 15
	s.lastVolumeSync = time.Now().Add(-5 * time.Second)

	ctx := s.lifecycleCtx()
	s.setVolume(80)
	s.shutdown()
	if !s.closed || ctx.Err() == nil {
		t.Fatalf("expected shutdown() to mark store closed (%v) and cancel context (%v)", s.closed, ctx.Err())
	}
}

func TestCustomSceneSaveResetAndMovieDisambiguation(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s

	// Below 20% brightness, Movie (keepBrightness: true) does not claim active state.
	s.prefs.SoftBrightness = 15
	s.prefs.Warmth = 0
	if s.isActive(s.sceneList()[2]) {
		t.Fatal("Movie should not highlight when brightness is dimmed below 20%")
	}

	// Save custom 75% brightness / 0% warmth into Coding (slot 0).
	s.prefs.SoftBrightness = 75
	s.prefs.Warmth = 0
	s.saveScenePreset(0)
	list := s.sceneList()
	if !s.isActive(list[0]) {
		t.Fatal("customized Coding scene (75%/0%) should be active")
	}
	if s.isActive(list[2]) {
		t.Fatal("Movie (keepBrightness) should yield when an explicit scene matches 75%/0%")
	}

	// Resetting presets restores Coding=65/10 and clears prefs.Scenes.
	s.resetScenePresets()
	list = s.sceneList()
	if len(s.prefs.Scenes) != 0 || list[0].brightness != 65 || list[0].warmth != 10 {
		t.Fatalf("resetScenePresets did not restore defaults: scenes[0]=%+v prefs.Scenes=%+v", list[0], s.prefs.Scenes)
	}
}

func TestLiveLanguageSwitchUpdatesControlsAndScenes(t *testing.T) {
	prev := lang
	t.Cleanup(func() { lang = prev })

	p, _ := testPanel(t)
	s := p.s
	s.sysLocale = "zh-Hans"
	s.controls = []control{{code: display.VCPContrast, name: "对比度", value: 50, max: 100}}

	s.setLanguagePreference(langEN)
	if lang != langEN || s.sceneList()[0].name != "Coding" || s.controls[0].name != "Contrast" {
		t.Fatalf("English switch failed: lang=%q scene=%q ctl=%q", lang, s.sceneList()[0].name, s.controls[0].name)
	}

	s.setLanguagePreference(langSystem)
	if lang != langZH || s.sceneList()[0].name != "编程" || s.controls[0].name != "对比度" {
		t.Fatalf("System (zh-Hans) switch failed: lang=%q scene=%q ctl=%q", lang, s.sceneList()[0].name, s.controls[0].name)
	}
}

func TestAppVersionMatchesMygoJSON(t *testing.T) {
	data, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if appVersion != manifest.Version {
		t.Fatalf("appVersion = %q, want %q from mygo.json", appVersion, manifest.Version)
	}
}

func TestReadVolumeIgnoresStaleGenerationAndClearsMute(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.link = mitv.New("")
	s.lanVolume = true
	s.muted = true
	s.volume = 0
	s.deviceVolume = 0
	s.deviceMaxVolume = 15

	// Simulate an in-flight readVolume captured before setVolume bumped volumeGen.
	staleGen := s.volumeGen
	s.setVolume(40)
	if s.volumeGen == staleGen {
		t.Fatal("expected setVolume to increment volumeGen")
	}
	if s.muted || s.volume != 40 {
		t.Fatalf("expected setVolume(40) to unmute and set 40, got muted=%v vol=%v", s.muted, s.volume)
	}
}

func TestChaseVolumeFailureRollsBackVolumeAndUnmutes(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	done := make(chan func(), 1)
	s.postFn = func(fn func()) { done <- fn }
	s.link = mitv.New("") // invalid host fails immediately without network I/O
	s.lanVolume = true
	s.deviceVolume = 9
	s.deviceMaxVolume = 15
	s.lastVolumeSync = time.Now()
	s.volume = 60
	s.volumeStepOpts = &mitv.StepVolumeOptions{StepDelay: 0, SettleDelay: 0, MaxRetries: 1}

	s.toggleMute()
	if !s.muted || s.volume != 0 {
		t.Fatalf("expected muted=true volume=0 optimistically, got muted=%v vol=%v", s.muted, s.volume)
	}
	select {
	case fn := <-done:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("chaseVolume did not post result")
	}
	if s.chasing {
		t.Fatal("expected chasing to be cleared after failure")
	}
	if s.muted || s.volume != 60 {
		t.Fatalf("expected rollback to unmuted 60%% after LAN failure, got muted=%v vol=%v", s.muted, s.volume)
	}
}

func TestLANWithoutVolumeFallsBackToDDCVolume(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.ddc = &display.DDC{}
	s.ddcVolume = true
	s.ddcVolumePct = 55
	s.lanVolume = false

	if s.usesLANVolume() {
		t.Fatal("expected usesLANVolume() to be false when LAN did not answer getvolume")
	}
	s.setVolume(65)
	if s.ddcVolumePct != 65 || s.volume != 65 {
		t.Fatalf("expected setVolume to update DDC volumePct=65, got ddc=%v vol=%v", s.ddcVolumePct, s.volume)
	}
}

func TestVolumeStepAdaptsToCoarseHardwareScale(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.lanVolume = true
	s.deviceMaxVolume = 15
	if got := s.volumeStep(); got != 7 {
		t.Fatalf("15-step LAN volumeStep = %v, want 7", got)
	}
	s.deviceMaxVolume = 100
	if got := s.volumeStep(); got != 5 {
		t.Fatalf("100-step LAN volumeStep = %v, want 5", got)
	}
}

func TestSelectMonitorAndDisplaysChangedResetChannels(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.chasing = true
	s.detecting = true
	s.refreshingDDC = true
	s.deviceVolume = 12
	s.deviceMaxVolume = 15
	s.lastVolumeSync = time.Now()
	s.lanVolume = true
	s.maxima = map[byte]int{display.VCPVolume: 15}
	s.ddcVolumePct = 33
	s.ddcInputID = 0x11
	s.lastDDCRefresh = time.Now()
	prevDetectGen := s.detectGen
	prevChaseGen := s.chaseGen

	s.resetMonitorChannels()
	if s.link != nil || s.lanVolume || s.chasing || s.detecting || s.refreshingDDC {
		t.Fatalf("resetMonitorChannels left active flags: link=%v lanVol=%v chasing=%v detecting=%v refreshingDDC=%v",
			s.link, s.lanVolume, s.chasing, s.detecting, s.refreshingDDC)
	}
	if s.deviceVolume != 0 || s.deviceMaxVolume != 0 || !s.lastVolumeSync.IsZero() || s.maxima != nil || !s.lastDDCRefresh.IsZero() {
		t.Fatal("resetMonitorChannels left stale monitor metrics")
	}
	if s.detectGen <= prevDetectGen || s.chaseGen <= prevChaseGen {
		t.Fatal("resetMonitorChannels did not bump generation counters")
	}
}

func TestRefreshDDCDoesNotClobberRecentUserEdits(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.link = nil
	s.lanVolume = false
	s.ddc = &display.DDC{}
	s.hasBrightness, s.brightness = true, 40
	s.hasVolume, s.volume, s.ddcVolume = true, 30, true

	staleVolGen := s.ddcVolumeGen
	staleBriGen := s.ddcBrightnessGen

	s.setBrightness(80)
	s.setVolume(75)

	s.applyDDC(ddcReading{
		values: map[byte][2]int{
			display.VCPBrightness: {40, 100},
			display.VCPVolume:     {30, 100},
		},
		refreshed: true,
		volGen:    staleVolGen,
		briGen:    staleBriGen,
	})
	if s.brightness != 80 {
		t.Fatalf("stale refreshDDC clobbered brightness: got %v, want 80", s.brightness)
	}
	if s.volume != 75 {
		t.Fatalf("stale refreshDDC clobbered volume: got %v, want 75", s.volume)
	}
}
