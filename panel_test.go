package main

import (
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"monitorbar/internal/display"
	"monitorbar/internal/mitv"
)

// testPanel is the panel over a store of fixed data, connected to the
// display over the LAN, without touching the system.
func testPanel(t testing.TB) (*panel, *[2]float64) {
	t.Helper()
	var gamma [2]float64
	s := &store{
		prefs:               &settings{SoftBrightness: 100, Theme: themeSystem},
		redraw:              func() {},
		setGamma:            func(b, w float64) error { gamma = [2]float64{b, w}; return nil },
		restoreGamma:        func() {},
		savedSoftBrightness: 100,
		savedWarmth:         0,
		savedInit:           true,
		monitor:             display.Monitor{Name: "Mi Monitor", Connection: "HDMI"},
		link:                mitv.New(""), // non-nil LAN channel; invalid host fails before network I/O
		inputs:              []mitv.Source{{ID: 23, Name: "HDMI1"}, {ID: 24, Name: "HDMI2"}, {ID: 29, Name: "DP"}, {ID: 30, Name: "USB-C"}},
		volume:              80, hasVolume: true, deviceVolume: 80,
	}
	for _, rate := range []int{160, 144, 120, 60} {
		for _, w := range []int{3360, 3200, 2560, 1920, 1600, 1280} {
			s.modes = append(s.modes, display.Mode{Width: w, Height: w * 9 / 16, PixelWidth: 2 * w, PixelHeight: w * 9 / 8, RefreshRate: rate})
		}
		for _, w := range []int{3840, 2560, 1920} {
			s.modes = append(s.modes, display.Mode{Width: w, Height: w * 9 / 16, PixelWidth: w, PixelHeight: w * 9 / 16, RefreshRate: rate})
		}
	}
	s.current, s.hasCurrent = s.modes[3], true // 1920 × 1080 HiDPI at 160 Hz
	s.updateDisplayCache()
	return &panel{s: s, maxContent: 850, arrowX: panelWidth / 2}, &gamma
}

func newTester(p *panel) *ui.Tester {
	tt := ui.NewTester(p.view, panelWidth, 1100)
	for range 3 { // the scroll area takes its content's height a frame later
		tt.Frame()
	}
	return tt
}

func TestOverview(t *testing.T) {
	p, _ := testPanel(t)
	tt := newTester(p)
	for _, want := range []string{"Mi Monitor", "HDMI · 1920 × 1080 @ 160Hz", "HDMI 1", "DP", "USB-C", "显示器音量", "已通过局域网连接 · 澎湃 OS 遥控"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q in %q", want, tt.Texts())
		}
	}
	if tt.HasText("硬件控制未就绪") {
		t.Error("the notice shows while connected")
	}
}

func TestSceneSetsGamma(t *testing.T) {
	p, gamma := testPanel(t)
	tt := newTester(p)
	if err := tt.Click("阅读"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if p.s.prefs.SoftBrightness != 50 || p.s.prefs.Warmth != 25 || *gamma != [2]float64{0.5, 0.25} {
		t.Errorf("brightness %v warmth %v gamma %v", p.s.prefs.SoftBrightness, p.s.prefs.Warmth, *gamma)
	}
}

func TestUnifiedControls(t *testing.T) {
	p, _ := testPanel(t)
	tt := newTester(p)
	for _, w := range []string{
		"画面", "亮度", "冷暖", "显示器音量", "音量",
		"编程", "阅读", "影音",
		"刷新率", "160 Hz",
	} {
		if !tt.HasText(w) {
			t.Errorf("missing %q in %q", w, tt.Texts())
		}
	}
}

// With no channel to the monitor, the panel shows what works and says
// nothing about what doesn't.
func TestNoChannelShowsNoUnsupportedText(t *testing.T) {
	p, _ := testPanel(t)
	p.s.link, p.s.inputs, p.s.hasVolume = nil, nil, false
	tt := newTester(p)
	for _, text := range tt.Texts() {
		for _, word := range []string{"不支持", "未找到", "未就绪", "需要显示器"} {
			if strings.Contains(text, word) {
				t.Errorf("panel shows %q", text)
			}
		}
	}
	if tt.HasText("输入源") || tt.HasText("显示器音量") || tt.HasText("已通过局域网连接 · 澎湃 OS 遥控") {
		t.Errorf("panel shows controls of a missing channel: %q", tt.Texts())
	}
	if !tt.HasText("亮度") {
		t.Error("brightness control is missing")
	}
}

// A monitor reached over DDC/CI alone gets its inputs, its backlight and
// the picture controls it answers.
func TestDDCOnly(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.link, s.inputs = nil, nil
	s.hasBrightness, s.brightness = true, 70
	s.ddcInputs = []mitv.Source{{ID: 0x0F, Name: display.InputName(0x0F)}, {ID: 0x11, Name: display.InputName(0x11)}}
	s.controls = []control{{code: display.VCPContrast, name: "对比度", value: 50, max: 100}}
	tt := newTester(p)
	for _, want := range []string{"输入源", "DDC/CI", "DP", "HDMI 1", "亮度", "70", "对比度", "显示器"} {
		if !tt.HasText(want) {
			t.Errorf("overview: missing %q in %q", want, tt.Texts())
		}
	}
	if err := tt.Click("阅读"); err != nil {
		t.Fatal(err)
	}
	if s.brightness != 50 || s.prefs.SoftBrightness != 100 {
		t.Errorf("reading scene: backlight %v, software %v; want the backlight dimmed", s.brightness, s.prefs.SoftBrightness)
	}
}

// shootPanel writes the panel as it is in tt to dir/name.png, cropped to
// the panel's natural height.
func shootPanel(t *testing.T, dir, name string, p *panel, tt *ui.Tester) {
	t.Helper()
	img := tt.Image()
	crop := img.SubImage(image.Rect(0, 0, img.Bounds().Dx(), p.height*2))
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, crop); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestSnapshots writes the panel in the dark appearance and in the light
// one as PNGs to $MONITORBAR_SNAPSHOTS, to look at.
func TestSnapshots(t *testing.T) {
	dir := os.Getenv("MONITORBAR_SNAPSHOTS")
	if dir == "" {
		t.Skip("set MONITORBAR_SNAPSHOTS to a directory")
	}
	for _, appearance := range []struct {
		suffix string
		dark   bool
	}{{"", true}, {"_light", false}} {
		p, _ := testPanel(t)
		tt := newTester(p)
		tt.SetScale(2)
		tt.SetDark(appearance.dark)
		tt.Frame()
		shootPanel(t, dir, "panel"+appearance.suffix, p, tt)

		if err := tt.Click("静音"); err == nil {
			tt.Frame()
			shootPanel(t, dir, "panel"+appearance.suffix+"_muted", p, tt)
		}

		// Capture user's exact state: Brightness 50%, Warmth 25%, Volume 19%
		p.s.hasBrightness = false
		p.s.prefs.SoftBrightness = 50
		p.s.prefs.Warmth = 25
		p.s.volume = 19
		p.s.deviceVolume = 19
		tt.Frame()
		shootPanel(t, dir, "panel"+appearance.suffix+"_user_state", p, tt)
	}
}

// The panel must report its natural height even while its window is
// shorter, or it could never grow to fit a notice.
func TestPanelReportsNaturalHeight(t *testing.T) {
	p, _ := testPanel(t)
	tt := ui.NewTester(p.view, panelWidth, 600)
	for range 6 {
		tt.Frame()
	}
	natural := p.height
	t.Logf("natural height in a 600 DIP window: %d", natural)
	if natural <= 600 {
		t.Fatalf("height %d is clamped to the window", natural)
	}
	p.s.notice = "一条提示，让内容变高。"
	for range 6 {
		tt.Frame()
	}
	if p.height <= natural {
		t.Fatalf("height %d did not grow past %d with a notice", p.height, natural)
	}
}

// A notice that appears after a click must grow the panel by itself, with
// no other frame asked for: panels draw only on demand.
func TestNoticeGrowsPanelWithoutInput(t *testing.T) {
	p, _ := testPanel(t)
	p.s.setGamma = func(b, w float64) error {
		if b <= 0.5 {
			return errors.New("display: the gamma table was refused")
		}
		return nil
	}
	tt := newTester(p)
	before := p.height
	if err := tt.Click("阅读"); err != nil { // Click draws only the frames the view asks for
		t.Fatal(err)
	}
	if !tt.HasText(gammaFailed()) {
		t.Fatalf("no notice in %q", tt.Texts())
	}
	if p.height <= before {
		t.Fatalf("height stayed %d after the notice appeared", p.height)
	}
}

// Mute is volume 0: the button drops the level to zero and restores it after.
func TestMuteIsVolumeZero(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.volume = 40
	tt := newTester(p)
	if err := tt.Click("静音"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !s.muted || s.volume != 0 {
		t.Fatalf("after mute: muted %v volume %v", s.muted, s.volume)
	}
	if !tt.HasText("已静音") {
		t.Errorf("no muted row in %q", tt.Texts())
	}
	// The muted row has a button that restores the previous level.
	if err := tt.Click("恢复音量"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.muted || s.volume != 40 {
		t.Fatalf("after unmute: muted %v volume %v, want 40", s.muted, s.volume)
	}
}

// The panel follows the system language: English locale shows English text.
func TestEnglishFollowsSystemLanguage(t *testing.T) {
	prev := lang
	t.Cleanup(func() { lang = prev; nameScenes() })
	useSystemLanguage("en-US")
	p, _ := testPanel(t)
	tt := newTester(p)
	for _, want := range []string{
		"Coding", "Reading", "Movie", "Picture", "Brightness", "Warmth",
		"Monitor volume", "Input", "Refresh rate",
		"Connected over LAN · HyperOS remote",
	} {
		if !tt.HasText(want) {
			t.Errorf("missing English %q in %q", want, tt.Texts())
		}
	}
	for _, bad := range []string{"画面", "亮度", "显示器音量", "编程", "已通过局域网连接"} {
		if tt.HasText(bad) {
			t.Errorf("Chinese %q still shown in English mode", bad)
		}
	}
	if err := tt.Click("Mute"); err != nil {
		t.Fatalf("clicking Mute in English: %v", err)
	}
	tt.Frame()
	if !p.s.muted || !tt.HasText("Muted") {
		t.Errorf("after English mute: muted %v texts %q", p.s.muted, tt.Texts())
	}
	if err := tt.Click("Restore volume"); err != nil {
		t.Fatalf("clicking Restore volume in English: %v", err)
	}
	tt.Frame()
	if p.s.muted {
		t.Errorf("after English unmute: still muted")
	}
}

func TestUseSystemLanguage(t *testing.T) {
	prev := lang
	t.Cleanup(func() { lang = prev; nameScenes() })
	for _, c := range []struct{ locale, want string }{
		{"zh-Hans", "zh"}, {"zh-CN", "zh"}, {"en-US", "en"}, {"en", "en"}, {"fr-FR", "en"},
	} {
		useSystemLanguage(c.locale)
		if lang != c.want {
			t.Errorf("locale %q -> lang %q, want %q", c.locale, lang, c.want)
		}
	}
}

// TestSnapshotsEN writes the English panel in both appearances when
// $MONITORBAR_SNAPSHOTS is set.
func TestSnapshotsEN(t *testing.T) {
	dir := os.Getenv("MONITORBAR_SNAPSHOTS")
	if dir == "" {
		t.Skip("set MONITORBAR_SNAPSHOTS to a directory")
	}
	prev := lang
	t.Cleanup(func() { lang = prev; nameScenes() })
	useSystemLanguage("en-US")
	for _, appearance := range []struct {
		suffix string
		dark   bool
	}{{"", true}, {"_light", false}} {
		p, _ := testPanel(t)
		tt := newTester(p)
		tt.SetScale(2)
		tt.SetDark(appearance.dark)
		tt.Frame()
		shootPanel(t, dir, "panel_en"+appearance.suffix, p, tt)

		if err := tt.Click("Mute"); err == nil {
			tt.Frame()
			shootPanel(t, dir, "panel_en"+appearance.suffix+"_muted", p, tt)
		}
	}
}

// The panel follows the system's appearance: light by default, dark when
// the system is dark, and it switches while it is open.
func TestFollowsSystemAppearance(t *testing.T) {
	p, _ := testPanel(t)
	tt := ui.NewTester(p.view, panelWidth, 1100)
	for range 3 {
		tt.Frame()
	}
	light := averageLightness(tt.Image())
	tt.SetDark(true)
	for range 3 {
		tt.Frame()
	}
	dark := averageLightness(tt.Image())
	if light-dark < 40 {
		t.Fatalf("light frame (%.0f) is not clearly lighter than dark (%.0f)", light, dark)
	}
	tt.SetDark(false)
	for range 3 {
		tt.Frame()
	}
	if back := averageLightness(tt.Image()); back-light > 2 || light-back > 2 {
		t.Fatalf("light frame (%.0f) did not come back after switching (got %.0f)", light, back)
	}
}

// averageLightness is the mean luma of the opaque pixels of a frame, 0 for
// its alpha.
func averageLightness(img *image.RGBA) float64 {
	var sum float64
	var n int
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			if c := img.RGBAAt(x, y); c.A > 0 {
				sum += 0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)
				n++
			}
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// Clicking a LAN input sends the switch command and clears inputVerified so no
// fake active highlight is shown, without overwriting DDC's LastInput.
func TestInputSelectionClearsUnverifiedHighlight(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.inputVerified = true   // e.g. from an earlier DDC probe
	s.prefs.LastInput = 0x11 // DDC VCP 0x60 HDMI 1 code must not be overwritten by LAN ID
	tt := newTester(p)
	if err := tt.Click("DP"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.input != 29 {
		t.Fatalf("after clicking DP: input %d, want 29", s.input)
	}
	if s.prefs.LastInput != 0x11 {
		t.Fatalf("LAN click overwrote DDC LastInput: got %d, want 0x11 (17)", s.prefs.LastInput)
	}
	if s.inputVerified {
		t.Fatalf("expected inputVerified to be cleared on LAN input click")
	}

	// In DDC mode (link == nil), clicking an input chip does persist LastInput.
	s.link = nil
	s.ddcInputs = []mitv.Source{{ID: 0x0F, Name: "DP"}, {ID: 0x11, Name: "HDMI 1"}}
	s.selectInput(s.ddcInputs[0])
	if s.prefs.LastInput != 0x0F {
		t.Fatalf("DDC click did not persist LastInput: got %d, want 0x0F (15)", s.prefs.LastInput)
	}
}

func TestRefreshRatesPreserveMaxAndDedupe(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s

	// 1. A 75Hz office monitor (75, 60): when active is 60, 75Hz must not disappear
	s.modes = []display.Mode{
		{Width: 1920, Height: 1080, PixelWidth: 1920, PixelHeight: 1080, RefreshRate: 75},
		{Width: 1920, Height: 1080, PixelWidth: 1920, PixelHeight: 1080, RefreshRate: 60},
		// Duplicate 60Hz mode (e.g. RGB vs YCbCr)
		{Width: 1920, Height: 1080, PixelWidth: 1920, PixelHeight: 1080, RefreshRate: 60},
	}
	s.current, s.hasCurrent = s.modes[1], true // current is 60Hz
	s.updateDisplayCache()

	if len(s.cachedShowRates) != 2 {
		t.Fatalf("expected 2 unique rates for [75, 60], got %d: %+v", len(s.cachedShowRates), s.cachedShowRates)
	}
	if s.cachedShowRates[0].RefreshRate != 75 || s.cachedShowRates[1].RefreshRate != 60 {
		t.Fatalf("expected [75, 60], got [%d, %d]", s.cachedShowRates[0].RefreshRate, s.cachedShowRates[1].RefreshRate)
	}

	// 2. A 165Hz gaming monitor: when active is 60, 165Hz max rate must be preserved
	s.modes = []display.Mode{
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 165},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 144},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 120},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 100},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 60},
	}
	s.current, s.hasCurrent = s.modes[4], true // active is 60Hz
	s.updateDisplayCache()

	has165, has60 := false, false
	for _, m := range s.cachedShowRates {
		if m.RefreshRate == 165 {
			has165 = true
		}
		if m.RefreshRate == 60 {
			has60 = true
		}
	}
	if !has165 || !has60 {
		t.Fatalf("expected max rate 165Hz and active rate 60Hz in cachedShowRates, got %+v", s.cachedShowRates)
	}
	// 3. A 360Hz e-sports panel (360, 240, 180, 165, 144, 120, 60) running at 144Hz:
	// must keep max (360), active (144), and baseline compatibility 60Hz.
	s.modes = []display.Mode{
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 360},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 240},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 180},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 165},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 144},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 120},
		{Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, RefreshRate: 60},
	}
	s.current, s.hasCurrent = s.modes[4], true // active is 144Hz
	s.updateDisplayCache()

	var gotRates []int
	for _, m := range s.cachedShowRates {
		gotRates = append(gotRates, m.RefreshRate)
	}
	wantRates := []int{360, 240, 144, 60}
	if len(gotRates) != len(wantRates) || gotRates[0] != 360 || gotRates[1] != 240 || gotRates[2] != 144 || gotRates[3] != 60 {
		t.Fatalf("expected %v for 360Hz panel at 144Hz, got %v", wantRates, gotRates)
	}
}

func TestLastInputRestoredForDDC(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.link = nil // DDC only
	s.prefs.LastInput = 17

	s.restoreLastInput([]mitv.Source{{ID: 15, Name: "VGA"}, {ID: 17, Name: "HDMI1"}, {ID: 18, Name: "HDMI2"}})
	if s.input != 17 {
		t.Fatalf("expected s.input to be restored to 17, got %d", s.input)
	}

	// Stale / invalid input ID should not be set
	s.input = 0
	s.prefs.LastInput = 99 // not in sources
	s.restoreLastInput([]mitv.Source{{ID: 15, Name: "VGA"}, {ID: 17, Name: "HDMI1"}})
	if s.input != 0 {
		t.Fatalf("expected invalid LastInput 99 to be ignored, got %d", s.input)
	}
}

func TestLANInputNotRestoredAsFakeActive(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.prefs.LastInput = 24 // previously clicked HDMI 2
	s.restoreLastInput(s.inputs)
	if s.input != 0 {
		t.Fatalf("LAN mode should not restore unverified LastInput as active, got %d", s.input)
	}
}

func TestHostPortDefaultAndManualDesignation(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	// testPanel has two HDMI ports (HDMI1=23, HDMI2=24) on an "HDMI" connection:
	// without manual designation, hostInput() returns 0 rather than guessing HDMI1.
	if got := s.hostInput(); got != 0 {
		t.Fatalf("expected ambiguous dual-HDMI hostInput() to return 0 until designated, got %d", got)
	}
	if !strings.Contains(s.inputNote(), "HDMI") || strings.Contains(s.inputNote(), "HDMI 1") {
		t.Fatalf("expected inputNote to show generic HDMI family without guessing HDMI 1, got %q", s.inputNote())
	}

	// "DisplayPort" connection matches single DP port (29) unambiguously
	s.monitor.Connection = "DisplayPort"
	if got := s.hostInput(); got != 29 {
		t.Fatalf("expected DisplayPort connection to match DP (29), got %d", got)
	}

	// "USB-C" connection matches single USB-C port (30) unambiguously
	s.monitor.Connection = "USB-C"
	if got := s.hostInput(); got != 30 {
		t.Fatalf("expected USB-C connection to match USB-C (30), got %d", got)
	}

	// Manually designating HDMI 2 (ID 24) on an HDMI connection resolves the ambiguity
	s.monitor.Connection = "HDMI"
	s.setHostInput(24)
	if s.prefs.HostInput != 24 {
		t.Fatalf("expected prefs.HostInput to be 24, got %d", s.prefs.HostInput)
	}
	if got := s.hostInput(); got != 24 {
		t.Fatalf("expected hostInput() to return 24, got %d", got)
	}
	if !strings.Contains(s.inputNote(), "HDMI 2") {
		t.Fatalf("expected inputNote to contain HDMI 2, got %q", s.inputNote())
	}
}

func TestTargetVolumeStepsScalesToHardwareMaxVolume(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.deviceMaxVolume = 15

	s.volumeTarget.Store(40)
	if step, maxV := s.targetVolumeSteps(); step != 6 || maxV != 15 {
		t.Fatalf("40%% of 15: got %d/%d, want 6/15", step, maxV)
	}
	s.volumeTarget.Store(60)
	if step, maxV := s.targetVolumeSteps(); step != 9 || maxV != 15 {
		t.Fatalf("60%% of 15: got %d/%d, want 9/15", step, maxV)
	}
	s.volumeTarget.Store(5000) // out-of-range target is clamped to 100% -> 15
	if step, maxV := s.targetVolumeSteps(); step != 15 || maxV != 15 {
		t.Fatalf("clamped target: got %d/%d, want 15/15", step, maxV)
	}
}

func TestShutdownBlocksFurtherGammaApplication(t *testing.T) {
	p, gamma := testPanel(t)
	s := p.s
	var restored bool
	s.restoreGamma = func() { restored = true }
	*gamma = [2]float64{1, 0}
	s.shutdown()
	if !restored {
		t.Fatal("expected shutdown to invoke restoreGamma")
	}
	s.prefs.SoftBrightness = 30
	s.applyGamma()
	if *gamma != [2]float64{1, 0} {
		t.Fatalf("expected applyGamma after shutdown to be ignored, got %v", *gamma)
	}
}

func TestApplyGammaMarksDirtyOnlyWhenChanged(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	if s.dirty {
		t.Fatal("expected clean store initially")
	}
	s.applyGamma() // no change from savedSoftBrightness=100, savedWarmth=0
	if s.dirty {
		t.Fatal("applyGamma marked dirty when neither SoftBrightness nor Warmth changed")
	}
	s.prefs.Warmth = 20
	s.applyGamma()
	if !s.dirty {
		t.Fatal("expected applyGamma to mark dirty after Warmth changed")
	}
}

func TestHardwareBrightnessLossResetsSoftwareBrightnessWithoutStacking(t *testing.T) {
	p, gamma := testPanel(t)
	s := p.s
	s.hasBrightness, s.brightness = true, 25
	s.prefs.SoftBrightness = 40 // stale software dimming from an earlier session
	s.prefs.Warmth = 30
	s.ddc = nil
	s.applyDDC(ddcReading{})
	if s.prefs.SoftBrightness != 100 {
		t.Fatalf("expected SoftBrightness reset to 100 on DDC loss, got %v", s.prefs.SoftBrightness)
	}
	if *gamma != [2]float64{1.0, 0.3} {
		t.Fatalf("expected gamma to keep warmth (0.3) at 100%% brightness (1.0), got %v", *gamma)
	}
	if s.notice == "" {
		t.Fatal("expected notice when hardware brightness is lost")
	}
}

// A panel open during the discovery cooldown must not start a /24 scan.
func TestConnectSkipsScanDuringCooldown(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.prefs.NetworkHost = ""
	s.lastDiscover = time.Now()
	s.connectWithScan(false)
	if s.detecting {
		t.Fatal("connectWithScan started a scan while the cooldown was active")
	}
}

// When DDC is lost and no LAN volume exists, the volume card must not keep a
// stale value that only DDC supplied.
func TestDDCLossClearsStaleVolume(t *testing.T) {
	p, _ := testPanel(t)
	s := p.s
	s.link = nil
	s.hasVolume, s.ddcVolume = true, true
	s.hasBrightness = false
	s.ddc = nil
	s.applyDDC(ddcReading{})
	if s.hasVolume {
		t.Fatal("DDC loss left a stale volume value visible")
	}
}

// When DDC brightness appears, software brightness must stop dimming (gamma
// brightness = 1) while warmth is preserved.
func TestDDCBrightnessReturnReappliesGamma(t *testing.T) {
	p, gamma := testPanel(t)
	s := p.s
	s.link = nil
	s.hasBrightness = false
	s.prefs.SoftBrightness = 50
	s.prefs.Warmth = 20
	s.ddc = &display.DDC{}
	s.applyDDC(ddcReading{values: map[byte][2]int{display.VCPBrightness: {70, 100}}})
	if !s.hasBrightness || s.brightness != 70 {
		t.Fatalf("expected hardware brightness 70, got has=%v value=%v", s.hasBrightness, s.brightness)
	}
	if *gamma != [2]float64{1, 0.2} {
		t.Fatalf("expected gamma (1, 0.2) once hardware brightness is active, got %v", *gamma)
	}
}

// The panel chrome should come from measured header/footer heights once a
// frame has rendered, not only from the conservative fallback.
func TestChromeHeightUsesMeasuredParts(t *testing.T) {
	p, _ := testPanel(t)
	newTester(p)
	if p.headerHeight <= 0 || p.footerHeight <= 0 {
		t.Fatalf("header/footer not measured: header %v footer %v", p.headerHeight, p.footerHeight)
	}
	if got := p.chromeHeight(); got <= arrowHeight {
		t.Fatalf("chrome height %v did not include the panel parts", got)
	}
}

// The scroll cap follows the measured chrome, so a growing footer cannot
// push the panel past the work area it was opened against.
func TestMaxContentFollowsMeasuredChrome(t *testing.T) {
	p, _ := testPanel(t)
	p.maxHeight = 600
	p.headerHeight, p.footerHeight = 60, 12
	p.updateMaxContent()
	before := p.maxContent
	if want := float32(600) - p.chromeHeight(); before != want {
		t.Fatalf("maxContent %v, want %v", before, want)
	}
	p.footerHeight = 38
	p.updateMaxContent()
	if p.maxContent >= before {
		t.Fatalf("maxContent did not shrink when footer grew: %v -> %v", before, p.maxContent)
	}
	if total := p.maxContent + p.chromeHeight(); total > 600 {
		t.Fatalf("panel would exceed the work area: %v > 600", total)
	}
}

// A footer that grows while the panel is open must update the scroll cap
// and settle p.height before rendering stops, even when inner content height
// itself does not change.
func TestMaxContentUpdatesAfterFooterGrowth(t *testing.T) {
	p, _ := testPanel(t)
	p.maxHeight = 350
	p.s.link = nil // empty 12pt footer first; inner (~400pt) exceeds maxContent
	tt := newTester(p)
	if p.footerHeight <= 0 {
		t.Fatalf("footer not measured: %v", p.footerHeight)
	}
	beforeCap := p.maxContent
	beforeHeight := p.height
	p.s.detecting = true // footer grows without changing inner content height
	tt.Frame()           // external frame + settle frames
	if p.footerHeight <= 12 {
		t.Fatalf("footer did not grow: %v", p.footerHeight)
	}
	want := float32(p.maxHeight) - p.chromeHeight()
	if p.maxContent > want+0.01 || p.maxContent < want-0.01 {
		t.Fatalf("maxContent %v, want %v after footer growth", p.maxContent, want)
	}
	if p.maxContent >= beforeCap {
		t.Fatalf("maxContent did not shrink: %v -> %v", beforeCap, p.maxContent)
	}
	if p.height != beforeHeight || p.height > p.maxHeight {
		t.Fatalf("panel height %d did not settle back to %d (maxHeight %d)", p.height, beforeHeight, p.maxHeight)
	}
}

// The ⋯ menu pins the appearance: the pick is saved and applied, and
// picking the current one again changes nothing.
func TestThemeMenu(t *testing.T) {
	p, _ := testPanel(t)
	var applied []mygo.ThemeSource
	p.s.applyTheme = func(src mygo.ThemeSource) { applied = append(applied, src) }
	tt := newTester(p)
	openMenu := func() {
		t.Helper()
		if err := tt.Click("更多"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if len(tt.Menu()) == 0 {
			t.Fatalf("the menu did not open: %v", tt.Texts())
		}
	}
	openMenu()
	found := false
	for _, label := range tt.Menu() {
		if label == "外观" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the menu has no appearance submenu: %v", tt.Menu())
	}

	if err := tt.ChooseMenuItem("外观", "深色"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if p.s.prefs.Theme != themeDark {
		t.Fatalf("saved theme %q, want %q", p.s.prefs.Theme, themeDark)
	}
	if len(applied) != 1 || applied[0] != mygo.ThemeDark {
		t.Fatalf("applied %v, want [dark]", applied)
	}

	openMenu() // the same pick again: already saved, nothing to do
	if err := tt.ChooseMenuItem("外观", "深色"); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 {
		t.Fatalf("picking the current theme applied it again: %v", applied)
	}

	openMenu()
	if err := tt.ChooseMenuItem("外观", "跟随系统"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if p.s.prefs.Theme != themeSystem {
		t.Fatalf("saved theme %q, want %q", p.s.prefs.Theme, themeSystem)
	}
	if len(applied) != 2 || applied[1] != mygo.ThemeSystem {
		t.Fatalf("applied %v, want [dark system]", applied)
	}

	openMenu()
	if err := tt.ChooseMenuItem("外观", "浅色"); err != nil {
		t.Fatal(err)
	}
	if p.s.prefs.Theme != themeLight || len(applied) != 3 || applied[2] != mygo.ThemeLight {
		t.Fatalf("light: saved %q, applied %v", p.s.prefs.Theme, applied)
	}
}

// BenchmarkPanelFrame measures one full frame of the open panel.
func BenchmarkPanelFrame(b *testing.B) {
	p, _ := testPanel(b)
	tt := ui.NewTester(p.view, panelWidth, 1100)
	for range 3 {
		tt.Frame()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		tt.Frame()
	}
}
