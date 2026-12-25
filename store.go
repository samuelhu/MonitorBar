package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"monitorbar/internal/display"
	"monitorbar/internal/mitv"
)

// scene is a convenience starting point for brightness and warmth.
type scene struct {
	name, zh, en, icon string
	brightness, warmth float64
	keepBrightness     bool // true when a scene should only change warmth
}

var defaultScenes = [3]scene{
	{zh: "编程", en: "Coding", icon: "code", brightness: 65, warmth: 10, keepBrightness: false},
	{zh: "阅读", en: "Reading", icon: "book", brightness: 50, warmth: 25, keepBrightness: false},
	{zh: "影音", en: "Movie", icon: "film", brightness: 0, warmth: 0, keepBrightness: true},
}

// store holds what the panel shows and the actions that change it. Its
// fields are read and written on the main thread only: network work runs in
// goroutines and hands its results back through post.
const discoverCooldown = 3 * time.Minute

type store struct {
	prefs        *settings
	sysLocale    string
	redraw       func()                                 // asks the open panel for a new frame
	postFn       func(func())                           // marshals async results to main thread; defaults to mygo.RunOnMain
	setGamma     func(brightness, warmth float64) error // the monitor's, replaced in tests
	restoreGamma func()                                 // display.RestoreGamma, replaced in tests

	ctx    context.Context
	cancel context.CancelFunc

	scenes     [3]scene
	scenesInit bool

	monitors   []display.Monitor
	monitor    display.Monitor
	modes      []display.Mode
	current    display.Mode
	hasCurrent bool

	captionStr        string
	cachedShowRates   []display.Mode // the refresh tiers the panel lists (handle-free copies)
	cachedResolutions []display.Mode // distinct resolution tiers (handle-free copies)

	link          *mitv.Link // the display's LAN remote, nil until found
	detecting     bool
	detectGen     uint64
	lastDiscover  time.Time
	inputs        []mitv.Source
	input         int  // the input chosen in the app, 0 before any
	inputVerified bool // true only when read directly from hardware (DDC/CI VCP 0x60)
	volume        float64
	hasVolume     bool
	lanVolume     bool // true when LAN remote answered getvolume
	muted         bool // volume 0 as mute; returnTo is the level to restore
	returnTo      float64

	launchAtLogin       bool
	applyTheme          func(mygo.ThemeSource) // applies a chosen appearance; nil in tests
	notice              string
	noticeGen           uint64
	noticeTimer         *time.Timer
	noticeDelay         time.Duration
	dirty               bool // prefs changed since the last save
	saveTimer           *time.Timer
	savedSoftBrightness float64
	savedWarmth         float64
	savedInit           bool
	gammaTimer          *time.Timer
	closed              bool

	volumeTarget    atomic.Int64
	volumeGen       uint64
	chaseGen        uint64
	deviceVolume    int // the display's volume in hardware steps as last known
	deviceMaxVolume int // the display's max volume step (default 100 when 0)
	lastVolumeSync  time.Time
	chasing         bool
	volumeStepOpts  *mitv.StepVolumeOptions // nil uses production pacing defaults; tests can override

	// DDC/CI, when the monitor answers it: hardware brightness, inputs and
	// volume (when the LAN remote has none), and picture controls.
	ddc              *display.DDC
	probingDDC       bool
	refreshingDDC    bool
	lastDDCRefresh   time.Time
	ddcVolumeGen     uint64
	ddcBrightnessGen uint64
	brightness       float64 // hardware %, meaningful when hasBrightness
	hasBrightness    bool
	ddcInputs        []mitv.Source
	ddcVolume        bool
	ddcVolumePct     float64
	ddcInputID       int
	ddcInputOK       bool
	controls         []control
	maxima           map[byte]int // the range of each VCP code
}

// control is a picture setting the monitor offers over DDC/CI.
type control struct {
	code  byte
	name  string
	value float64
	max   int
}

// controlCatalog lists the settings shown when the monitor answers them.
var controlCatalog = []struct {
	code   byte
	zh, en string
}{
	{display.VCPContrast, "对比度", "Contrast"},
	{display.VCPSharpness, "锐度", "Sharpness"},
	{display.VCPRedGain, "红色增益", "Red gain"},
	{display.VCPGreenGain, "绿色增益", "Green gain"},
	{display.VCPBlueGain, "蓝色增益", "Blue gain"},
}

func newStore(sysLocale string) *store {
	prefs := loadSettings()
	applyLanguagePreference(prefs.Language, sysLocale)
	ctx, cancel := context.WithCancel(context.Background())
	s := &store{
		prefs:         prefs,
		sysLocale:     sysLocale,
		redraw:        func() {},
		restoreGamma:  display.RestoreGamma,
		ctx:           ctx,
		cancel:        cancel,
		launchAtLogin: mygo.App.OpenAtLogin(),
		noticeDelay:   4 * time.Second,
	}
	s.loadScenesFromPrefs()
	s.refreshDisplay()
	if s.monitor.External && s.monitor.Key() != "" {
		s.prefs.loadForDisplay(s.monitor.Key())
	}
	s.savedSoftBrightness = s.prefs.SoftBrightness
	s.savedWarmth = s.prefs.Warmth
	s.savedInit = true
	s.setGamma = func(b, w float64) error { return s.monitor.SetGamma(b, w) }
	s.applyGamma()
	return s
}

func (s *store) lifecycleCtx() context.Context {
	if s.ctx == nil {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	return s.ctx
}

func (s *store) dispatch(fn func()) {
	if s.postFn != nil {
		s.postFn(fn)
		return
	}
	mygo.RunOnMain(fn)
}

// post runs fn on the main thread, then redraws.
func (s *store) post(fn func()) {
	s.dispatch(func() {
		if s.closed {
			return
		}
		fn()
		s.redraw()
	})
}

func (s *store) markDirty() {
	s.dirty = true
	if s.prefs == nil || s.prefs.path == "" || s.closed {
		return
	}
	if s.saveTimer != nil {
		s.saveTimer.Stop()
	}
	s.saveTimer = time.AfterFunc(time.Second, func() {
		s.post(func() {
			s.save()
		})
	})
}

// setNotice displays a banner and schedules auto-dismissal using a generation
// counter so an older timer never clears a newer notice.
func (s *store) setNotice(msg string) {
	s.notice = msg
	s.noticeGen++
	if s.noticeTimer != nil {
		s.noticeTimer.Stop()
		s.noticeTimer = nil
	}
	if msg != "" && s.noticeDelay > 0 && !s.closed {
		gen := s.noticeGen
		s.noticeTimer = time.AfterFunc(s.noticeDelay, func() {
			s.post(func() {
				if s.noticeGen == gen {
					s.notice = ""
				}
			})
		})
	}
}

// MARK: Picture & Scenes

func (s *store) sceneList() []scene {
	if !s.scenesInit {
		s.scenes = defaultScenes
		s.scenesInit = true
	}
	for i := range s.scenes {
		s.scenes[i].name = tr(s.scenes[i].zh, s.scenes[i].en)
	}
	return s.scenes[:]
}

func (s *store) loadScenesFromPrefs() {
	s.scenes = defaultScenes
	s.scenesInit = true
	if s.prefs == nil || len(s.prefs.Scenes) != len(s.scenes) {
		return
	}
	for i, p := range s.prefs.Scenes {
		s.scenes[i].brightness = p.Brightness
		s.scenes[i].warmth = p.Warmth
		s.scenes[i].keepBrightness = p.KeepBrightness
	}
}

func (s *store) saveScenePreset(idx int) {
	list := s.sceneList()
	if idx < 0 || idx >= len(list) || s.prefs == nil {
		return
	}
	b := math.Round(s.effectiveBrightness())
	w := math.Round(s.prefs.Warmth)
	s.scenes[idx].brightness = b
	s.scenes[idx].warmth = w
	s.scenes[idx].keepBrightness = false

	s.prefs.Scenes = make([]scenePreset, len(s.scenes))
	for i, sc := range s.scenes {
		s.prefs.Scenes[i] = scenePreset{
			Brightness:     sc.brightness,
			Warmth:         sc.warmth,
			KeepBrightness: sc.keepBrightness,
		}
	}
	s.markDirty()
	s.save()
	s.setNotice(fmt.Sprintf(tr("已将当前亮度与色温保存至「%s」", "Saved current levels to %s"), tr(s.scenes[idx].zh, s.scenes[idx].en)))
}

func (s *store) resetScenePresets() {
	if s.prefs == nil {
		return
	}
	s.prefs.Scenes = nil
	s.scenes = defaultScenes
	s.scenesInit = true
	s.markDirty()
	s.save()
	s.setNotice(tr("已恢复默认场景预设", "Restored default scene presets"))
}

// apply sets a scene's brightness, on the backlight when DDC/CI reaches it,
// and its warmth.
func (s *store) apply(sc scene) {
	if !sc.keepBrightness {
		if s.hasBrightness {
			s.setBrightness(sc.brightness)
		} else {
			s.prefs.SoftBrightness = sc.brightness
		}
	}
	s.prefs.Warmth = sc.warmth
	s.applyGamma()
}

func (s *store) isActive(sc scene) bool {
	if math.Abs(s.prefs.Warmth-sc.warmth) >= 1 {
		return false
	}
	eff := s.effectiveBrightness()
	if !sc.keepBrightness {
		return math.Abs(eff-sc.brightness) < 1
	}
	// A keepBrightness preset (e.g. Movie D65) yields if an explicit
	// brightness+warmth preset matches the exact current state, or when
	// brightness is dimmed below 20% where "Movie" would be misleading.
	if eff < 20 {
		return false
	}
	for _, other := range s.sceneList() {
		if !other.keepBrightness && math.Abs(eff-other.brightness) < 1 && math.Abs(s.prefs.Warmth-other.warmth) < 1 {
			return false
		}
	}
	return true
}

// effectiveBrightness is the backlight's when DDC/CI reaches it, else the
// software dimming's.
func (s *store) effectiveBrightness() float64 {
	if s.hasBrightness {
		return s.brightness
	}
	return s.prefs.SoftBrightness
}

func gammaFailed() string {
	return tr("调光失败：系统拒绝了这个设置。", "Dimming failed: the system refused the setting.")
}

func (s *store) applyGamma() {
	if s.closed {
		return
	}
	if !s.savedInit || s.prefs.SoftBrightness != s.savedSoftBrightness || s.prefs.Warmth != s.savedWarmth {
		s.savedSoftBrightness = s.prefs.SoftBrightness
		s.savedWarmth = s.prefs.Warmth
		s.savedInit = true
		s.markDirty()
	}
	brightness := s.prefs.SoftBrightness / 100
	if s.hasBrightness {
		brightness = 1 // DDC/CI owns brightness; gamma only adjusts warmth.
	}
	err := s.setGamma(brightness, s.prefs.Warmth/100)
	switch {
	case err != nil:
		s.setNotice(gammaFailed())
	case s.notice == gammaFailed():
		s.setNotice("")
	}
}

// MARK: Network (HyperOS)

// sources are the inputs to switch between: the LAN remote's, else DDC/CI's.
func (s *store) sources() []mitv.Source {
	if s.link != nil {
		return s.inputs
	}
	return s.ddcInputs
}

// inputChannel names how inputs are switched, for the inputs card.
func (s *store) inputChannel() string {
	if s.link != nil {
		return tr("局域网", "LAN")
	}
	return "DDC/CI"
}

// hostInput returns the source ID corresponding to this host's physical cable
// when known unambiguously (manual designation, DDC-verified active input, or
// a single port matching the OS-reported cable type).
func (s *store) hostInput() int {
	sources := s.sources()
	if s.prefs != nil && s.prefs.HostInput != 0 {
		for _, src := range sources {
			if src.ID == s.prefs.HostInput {
				return s.prefs.HostInput
			}
		}
	}
	if s.inputVerified && s.input != 0 {
		for _, src := range sources {
			if src.ID == s.input {
				return s.input
			}
		}
	}
	conn := strings.ToUpper(strings.TrimSpace(s.monitor.Connection))
	if conn == "" {
		return 0
	}
	isHDMI := strings.Contains(conn, "HDMI")
	isDP := strings.Contains(conn, "DISPLAYPORT") || conn == "DP" || strings.HasPrefix(conn, "DP ")
	isUSBC := strings.Contains(conn, "USB-C") || strings.Contains(conn, "TYPE-C") || strings.Contains(conn, "THUNDERBOLT")
	var matches []int
	for _, src := range sources {
		upper := strings.ToUpper(strings.TrimSpace(src.Name))
		switch {
		case isHDMI && strings.HasPrefix(upper, "HDMI"):
			matches = append(matches, src.ID)
		case isDP && (strings.HasPrefix(upper, "DP") || strings.HasPrefix(upper, "DISPLAYPORT")):
			matches = append(matches, src.ID)
		case isUSBC && (strings.HasPrefix(upper, "USB-C") || strings.HasPrefix(upper, "TYPE-C")):
			matches = append(matches, src.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return 0
}

// setHostInput manually designates which port is connected to this host.
func (s *store) setHostInput(id int) {
	if s.prefs == nil {
		return
	}
	s.prefs.HostInput = id
	s.markDirty()
	s.save()
	var name string
	for _, src := range s.sources() {
		if src.ID == id {
			name = formatSourceName(src.Name)
			break
		}
	}
	if name == "" {
		name = strconv.Itoa(id)
	}
	s.setNotice(fmt.Sprintf(tr("已将 %s 设为本机接口", "Set %s as host connection"), name))
}

// inputNote pairs the host's physical cable with the control channel.
func (s *store) inputNote() string {
	return s.inputNoteFor(s.hostInput())
}

// inputNoteFor formats the input header note using a pre-resolved hostID so
// callers rendering the routing card do not evaluate hostInput() twice.
func (s *store) inputNoteFor(hostID int) string {
	channel := s.inputChannel()
	var hostPortName string
	for _, src := range s.sources() {
		if src.ID == hostID {
			hostPortName = formatSourceName(src.Name)
			break
		}
	}
	if hostPortName != "" {
		return fmt.Sprintf(tr("本机 %s · %s", "Host %s · %s"), hostPortName, channel)
	}
	if s.monitor.Connection != "" {
		return fmt.Sprintf(tr("本机 %s · %s", "Host %s · %s"), s.monitor.Connection, channel)
	}
	return channel
}

// pictureNote says where brightness is applied: hardware backlight or gamma.
func (s *store) pictureNote() string {
	if s.hasBrightness {
		return tr("硬件背光", "Hardware backlight")
	}
	return tr("软件调光", "Software dimming")
}

func (s *store) usesLANVolume() bool {
	return s.link != nil && s.lanVolume
}

// volumeStep returns the slider +/- button increment. On coarse LAN step
// scales (e.g. 15 steps = 6.67%/step), rounding up ensures every click moves
// at least one hardware step instead of snapping back.
func (s *store) volumeStep() float64 {
	if s.usesLANVolume() && s.deviceMaxVolume > 0 {
		return max(5.0, math.Ceil(100.0/float64(s.deviceMaxVolume)))
	}
	return 5
}

// fallbackToDDC restores DDC-backed volume and input telemetry when the LAN
// remote is absent or disconnects during a rescan.
func (s *store) fallbackToDDC() {
	s.inputs = nil
	s.lanVolume = false
	s.chasing = false
	s.chaseGen++
	s.volumeGen++
	s.muted = false
	if s.ddc != nil && s.ddcVolume {
		s.volume = s.ddcVolumePct
		s.hasVolume = true
	} else {
		s.hasVolume = false
	}
	if s.ddc != nil && s.ddcInputOK {
		s.input = s.ddcInputID
		s.inputVerified = true
	} else {
		s.inputVerified = false
		s.restoreLastInput(s.ddcInputs)
	}
}

// connectWithScan probes the cached host first; if unusable (or empty), it
// runs a subnet Discover scan only when forceDiscover is true or the scan
// cooldown has elapsed.
func (s *store) connectWithScan(forceDiscover bool) {
	if s.detecting || s.closed {
		return
	}
	cached := ""
	if s.prefs != nil {
		cached = s.prefs.NetworkHost
	}
	canDiscover := forceDiscover || s.lastDiscover.IsZero() || time.Since(s.lastDiscover) >= discoverCooldown
	if cached == "" && !canDiscover {
		return
	}
	s.detecting = true
	gen := s.detectGen
	parentCtx := s.lifecycleCtx()
	targetMon := s.monitor

	go func() {
		type lanProbe struct {
			link      *mitv.Link
			sources   []mitv.Source
			rawVol    int
			maxVol    int
			volumeErr error
		}
		probeLink := func(host string, preSources []mitv.Source, verified bool) lanProbe {
			if host == "" || parentCtx.Err() != nil {
				return lanProbe{volumeErr: errors.New("mitv: no host")}
			}
			candidate := mitv.New(host)
			if !verified {
				ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
				monitor := candidate.IsMonitorContext(ctx)
				cancel()
				if !monitor {
					return lanProbe{volumeErr: errors.New("mitv: cached host is not a monitor")}
				}
			}
			sources := preSources
			if len(sources) == 0 {
				ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
				var err error
				sources, err = candidate.SourcesContext(ctx)
				cancel()
				if err != nil || len(sources) == 0 {
					return lanProbe{volumeErr: err}
				}
			}
			volCtx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
			rawVol, maxVol, volumeErr := candidate.VolumeRawContext(volCtx)
			cancel()
			return lanProbe{link: candidate, sources: sources, rawVol: rawVol, maxVol: maxVol, volumeErr: volumeErr}
		}

		result := lanProbe{}
		if cached != "" {
			result = probeLink(cached, nil, false)
		}
		didDiscover := false
		if result.link == nil && canDiscover && parentCtx.Err() == nil {
			didDiscover = true
			if host, sources, err := mitv.DiscoverMonitorContext(parentCtx); err == nil {
				result = probeLink(host, sources, true)
			}
		}
		s.post(func() {
			if s.detectGen != gen || s.monitor != targetMon {
				return
			}
			s.detecting = false
			if didDiscover {
				s.lastDiscover = time.Now()
			}
			s.link = result.link
			if result.link == nil {
				s.fallbackToDDC()
				return
			}
			// LAN remote has no current-source telemetry; never carry a DDC
			// inputVerified flag onto LAN source chips.
			s.inputVerified = false
			s.prefs.NetworkHost = result.link.Host
			s.markDirty()
			s.save()
			slices.SortFunc(result.sources, func(a, b mitv.Source) int { return a.ID - b.ID })
			s.inputs = result.sources
			if result.volumeErr == nil && result.maxVol > 0 {
				s.lanVolume = true
				s.deviceVolume, s.deviceMaxVolume = result.rawVol, result.maxVol
				s.lastVolumeSync = time.Now()
				pct := mitv.StepToPercent(result.rawVol, result.maxVol)
				s.volume, s.hasVolume = float64(pct), true
				if pct > 0 {
					s.muted = false
				}
			} else {
				s.lanVolume = false
				if s.ddc != nil && s.ddcVolume {
					s.volume, s.hasVolume = s.ddcVolumePct, true
				} else {
					s.hasVolume = false
				}
			}
		})
	}()
}

func (s *store) selectInput(src mitv.Source) {
	s.input = src.ID
	link := s.link
	if link == nil {
		s.prefs.LastInput = src.ID
		s.markDirty()
		if s.ddc != nil {
			s.ddc.Set(display.VCPInput, src.ID)
		}
		return
	}
	// LAN switching is fire-and-forget; never show a fake verified highlight
	// or overwrite DDC VCP LastInput with LAN source IDs.
	s.inputVerified = false
	label := formatSourceName(src.Name)
	s.setNotice(tr("已向显示器发送切换指令：", "Switch command sent: ") + label)
	parentCtx := s.lifecycleCtx()
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 2500*time.Millisecond)
		err := link.SelectContext(ctx, src.ID)
		cancel()
		if err != nil && parentCtx.Err() == nil {
			s.post(func() {
				s.setNotice(tr("切换到 ", "Switching to ") + label + tr(" 失败：显示器没有响应", " failed: the display did not answer"))
			})
		}
	}()
}

// matchSourceSpec resolves a CLI input identifier (port name such as "DP" or
// "HDMI 1", decimal ID, or hex code) against available sources.
func matchSourceSpec(sources []mitv.Source, spec string) (mitv.Source, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return mitv.Source{}, false
	}
	norm := normalizePortToken(spec)
	for _, src := range sources {
		if normalizePortToken(src.Name) == norm || normalizePortToken(formatSourceName(src.Name)) == norm {
			return src, true
		}
	}
	if id, err := strconv.ParseInt(spec, 0, 32); err == nil && id > 0 {
		for _, src := range sources {
			if src.ID == int(id) {
				return src, true
			}
		}
		return mitv.Source{ID: int(id), Name: spec}, true
	}
	return mitv.Source{}, false
}

// selectInputBySpec matches a CLI input identifier (numeric ID, hex code, or
// port name such as "DP" or "HDMI 1") against available sources.
func (s *store) selectInputBySpec(spec string) bool {
	src, ok := matchSourceSpec(s.sources(), spec)
	if !ok {
		return false
	}
	s.selectInput(src)
	return true
}

func normalizePortToken(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, "_", "")
	if s == "DISPLAYPORT" || s == "DISPLAYPORT1" {
		return "DP"
	}
	if s == "TYPEC" || s == "THUNDERBOLT" {
		return "USBC"
	}
	return s
}

func (s *store) setVolume(percent float64) {
	percent = max(0, min(percent, 100))
	s.volumeGen++
	if percent > 0 {
		s.muted = false
	}
	s.volume = percent
	if !s.usesLANVolume() {
		s.ddcVolumeGen++
		s.ddcVolumePct = percent
		s.setDDC(display.VCPVolume, percent)
		return
	}
	s.volumeTarget.Store(int64(math.Round(percent)))
	s.chaseVolume()
}

// toggleMute mutes by setting volume to 0, and restores the level it had.
func (s *store) toggleMute() {
	if s.muted {
		s.muted = false
		s.setVolume(max(s.returnTo, 1))
		return
	}
	s.returnTo = max(s.volume, 1)
	s.muted = true
	s.setVolume(0)
}

func (s *store) targetVolumeSteps() (target, maxVol int) {
	maxVol = s.deviceMaxVolume
	if maxVol <= 0 {
		maxVol = 100
	}
	return mitv.PercentToStep(int(s.volumeTarget.Load()), maxVol), maxVol
}

// chaseVolume drives the HyperOS remote toward the latest target using paced
// ±1 key events and closed-loop getvolume verification.
func (s *store) chaseVolume() {
	if !s.usesLANVolume() || s.chasing || s.closed {
		return
	}
	s.chasing = true
	s.chaseGen++
	gen := s.chaseGen
	link := s.link
	startRaw := s.deviceVolume
	startMax := s.deviceMaxVolume
	synced := !s.lastVolumeSync.IsZero() && time.Since(s.lastVolumeSync) <= 2*time.Second && startMax > 0
	opts := mitv.StepVolumeOptions{StepDelay: -1, SettleDelay: -1, MaxRetries: 2}
	if s.volumeStepOpts != nil {
		opts = *s.volumeStepOpts
	}
	parentCtx := s.lifecycleCtx()

	go func() {
		actual, maxVol, verified, err := link.StepVolumeContext(
			parentCtx,
			startRaw,
			startMax,
			synced,
			func() int { return int(s.volumeTarget.Load()) },
			opts,
		)
		s.post(func() {
			if s.chaseGen != gen || s.link != link {
				return
			}
			s.chasing = false
			if maxVol > 0 {
				s.deviceVolume = actual
				s.deviceMaxVolume = maxVol
				if verified {
					s.lastVolumeSync = time.Now()
				}
			}
			if err != nil && parentCtx.Err() == nil {
				s.setNotice(tr("调节音量失败：显示器没有响应", "Volume failed: the display did not answer"))
				if s.deviceMaxVolume > 0 {
					pct := mitv.StepToPercent(s.deviceVolume, s.deviceMaxVolume)
					s.volume = float64(pct)
					if pct > 0 {
						s.muted = false
					}
				}
				return
			}
			if s.deviceMaxVolume > 0 {
				if target, _ := s.targetVolumeSteps(); target != actual && !verified {
					s.chaseVolume() // slider moved after stepping finished
				} else if verified {
					pct := mitv.StepToPercent(actual, maxVol)
					s.volume = float64(pct)
					if pct > 0 {
						s.muted = false
					}
				}
			}
		})
	}()
}

func (s *store) readVolume() {
	link := s.link
	if link == nil || s.closed {
		return
	}
	gen := s.volumeGen
	parentCtx := s.lifecycleCtx()
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
		rawVol, maxVol, err := link.VolumeRawContext(ctx)
		cancel()
		if err != nil || maxVol <= 0 || parentCtx.Err() != nil {
			return
		}
		s.post(func() {
			if s.link != link {
				return
			}
			s.lanVolume = true
			s.hasVolume = true
			if s.chasing || s.volumeGen != gen {
				return
			}
			s.deviceVolume, s.deviceMaxVolume = rawVol, maxVol
			s.lastVolumeSync = time.Now()
			pct := mitv.StepToPercent(rawVol, maxVol)
			s.volume = float64(pct)
			if pct > 0 {
				s.muted = false
			}
		})
	}()
}

// MARK: DDC/CI

// probeDDC looks for DDC/CI on the monitor, in the background. A monitor
// that doesn't answer simply gets no DDC controls.
func (s *store) probeDDC() {
	if s.probingDDC || s.closed {
		return
	}
	s.probingDDC = true
	if old := s.ddc; old != nil {
		s.ddc = nil
		go old.Close()
	}
	m := s.monitor
	parentCtx := s.lifecycleCtx()
	go func() {
		d, err := m.OpenDDC()
		if parentCtx.Err() != nil {
			if d != nil {
				d.Close()
			}
			return
		}
		var r ddcReading
		if err == nil {
			r = readDDC(d, m.Name, true)
		}
		if parentCtx.Err() != nil {
			if d != nil {
				d.Close()
			}
			return
		}
		s.dispatch(func() {
			if s.closed {
				if d != nil {
					go d.Close()
				}
				return
			}
			if s.monitor != m {
				if d != nil {
					go d.Close()
				}
				s.probingDDC = false
				s.probeDDC()
				return
			}
			s.probingDDC = false
			s.ddc = d
			if d != nil {
				s.lastDDCRefresh = time.Now()
			} else {
				s.lastDDCRefresh = time.Time{}
			}
			s.applyDDC(r)
			s.redraw()
		})
	}()
}

// ddcReading is what the monitor reported over DDC/CI.
type ddcReading struct {
	values    map[byte][2]int // value and maximum of each code that answered
	inputs    []mitv.Source
	refreshed bool // values only: inputs and controls were not read again
	volGen    uint64
	briGen    uint64
}

// readDDC reads the values the panel shows; with all, also the inputs the
// capability string lists and which picture controls answer. Any initial
// readings captured during OpenDDC are reused once to save I2C bus time.
func readDDC(d *display.DDC, model string, all bool) ddcReading {
	r := ddcReading{values: map[byte][2]int{}, refreshed: !all}
	for k, v := range d.TakeInitial() {
		r.values[k] = v
	}
	codes := []byte{display.VCPBrightness, display.VCPVolume, display.VCPInput}
	if all {
		for _, c := range controlCatalog {
			codes = append(codes, c.code)
		}
		for _, id := range display.ParseCapabilities(d.Capabilities())[display.VCPInput] {
			r.inputs = append(r.inputs, mitv.Source{ID: id, Name: display.InputNameFor(model, id)})
		}
	}
	for _, code := range codes {
		if _, already := r.values[code]; already {
			continue
		}
		if v, maxVal, ok := d.Get(code); ok && maxVal > 0 {
			r.values[code] = [2]int{v, maxVal}
		}
	}
	return r
}

func (s *store) onHardwareBrightnessLost() {
	// Reset software brightness to 100% so the LUT only preserves warmth and
	// never stacks dimming on top of the monitor's retained hardware backlight.
	s.prefs.SoftBrightness = 100
	s.applyGamma()
	s.setNotice(tr("硬件背光控制已断开，已改用软件调光（100%）", "Hardware backlight unavailable; switched to software dimming (100%)"))
}

func (s *store) applyDDC(r ddcReading) {
	if s.ddc == nil {
		wasHardwareBrightness := s.hasBrightness
		s.hasBrightness = false
		s.ddcVolume, s.ddcVolumePct = false, 0
		s.ddcInputs = nil
		s.ddcInputID, s.ddcInputOK = 0, false
		s.controls = nil
		s.inputVerified = false
		if s.link == nil {
			s.hasVolume = false // DDC may have been the only volume source
		}
		if wasHardwareBrightness {
			s.onHardwareBrightnessLost()
		}
		return
	}
	wasHardwareBrightness := s.hasBrightness
	if s.maxima == nil {
		s.maxima = map[byte]int{}
	}
	for code, v := range r.values {
		s.maxima[code] = v[1]
	}
	percent := func(code byte) (float64, bool) {
		v, ok := r.values[code]
		return float64(v[0]) * 100 / float64(v[1]), ok
	}
	if v, ok := percent(display.VCPBrightness); ok {
		if !r.refreshed || s.ddcBrightnessGen == r.briGen {
			s.brightness, s.hasBrightness = v, true
		}
	} else if !r.refreshed {
		s.hasBrightness = false
	}
	if v, ok := percent(display.VCPVolume); ok {
		if !r.refreshed || s.ddcVolumeGen == r.volGen {
			s.ddcVolume, s.ddcVolumePct = true, v
			if !s.usesLANVolume() && !s.chasing {
				s.volume, s.hasVolume = v, true
				if v > 0 {
					s.muted = false
				}
			}
		}
	} else if !r.refreshed {
		s.ddcVolume, s.ddcVolumePct = false, 0
	}
	if v, ok := r.values[display.VCPInput]; ok {
		s.ddcInputID, s.ddcInputOK = v[0]&0xFF, true
		if s.link == nil {
			s.input = s.ddcInputID
			s.inputVerified = true
			s.prefs.LastInput = s.input
			s.markDirty()
		}
	} else if !r.refreshed {
		s.ddcInputID, s.ddcInputOK = 0, false
		if s.link == nil {
			s.inputVerified = false
		}
	}
	if r.refreshed {
		return
	}
	s.ddcInputs = r.inputs
	s.restoreLastInput(s.ddcInputs)
	s.controls = nil
	for _, c := range controlCatalog {
		if v, ok := r.values[c.code]; ok {
			s.controls = append(s.controls, control{
				code:  c.code,
				name:  tr(c.zh, c.en),
				value: float64(v[0]),
				max:   v[1],
			})
		}
	}
	if wasHardwareBrightness && !s.hasBrightness {
		s.onHardwareBrightnessLost()
	} else if !wasHardwareBrightness && s.hasBrightness {
		s.applyGamma()
	}
}

// refreshDDC rereads the values the monitor's own buttons may have changed.
func (s *store) refreshDDC() {
	d := s.ddc
	if d == nil || s.probingDDC || s.refreshingDDC || s.closed {
		return
	}
	if !s.lastDDCRefresh.IsZero() && time.Since(s.lastDDCRefresh) < 5*time.Second {
		return
	}
	s.refreshingDDC = true
	model := s.monitor.Name
	volGen := s.ddcVolumeGen
	briGen := s.ddcBrightnessGen
	parentCtx := s.lifecycleCtx()
	go func() {
		if parentCtx.Err() != nil {
			return
		}
		r := readDDC(d, model, false)
		r.volGen = volGen
		r.briGen = briGen
		s.post(func() {
			if s.ddc != d {
				return
			}
			s.refreshingDDC = false
			s.lastDDCRefresh = time.Now()
			s.applyDDC(r)
		})
	}()
}

// setBrightness sets the backlight over DDC/CI.
func (s *store) setBrightness(percent float64) {
	s.ddcBrightnessGen++
	s.brightness = max(0, min(percent, 100))
	s.setDDC(display.VCPBrightness, s.brightness)
}

// setDDC writes a percentage scaled to the code's range.
func (s *store) setDDC(code byte, percent float64) {
	if s.ddc == nil {
		return
	}
	maxVal := s.maxima[code]
	if maxVal == 0 {
		maxVal = 100
	}
	s.ddc.Set(code, int(math.Round(percent/100*float64(maxVal))))
}

func (s *store) setControl(i int) {
	if s.ddc != nil && i >= 0 && i < len(s.controls) {
		s.ddc.Set(s.controls[i].code, int(math.Round(s.controls[i].value)))
	}
}

// MARK: Display modes & Multi-display selection

func (s *store) applyMode(m display.Mode) {
	target := m
	for _, live := range s.modes {
		if live.ID() == m.ID() {
			target = live
			break
		}
	}
	if err := s.monitor.Apply(target); err != nil {
		s.setNotice(tr("切换失败，显示器拒绝了该模式", "Switch failed: the display refused the mode"))
	} else {
		hi := ""
		if target.HiDPI() {
			hi = " HiDPI"
		}
		s.setNotice(tr("已切换到 ", "Switched to ") + target.Title() + hi + " · " + strconv.Itoa(target.RefreshRate) + " Hz")
	}
	s.refreshDisplay()
}

func (s *store) resetMonitorChannels() {
	if old := s.ddc; old != nil {
		s.ddc = nil
		go old.Close()
	}
	s.link = nil
	s.inputs = nil
	s.ddcInputs = nil
	s.controls = nil
	s.maxima = nil
	s.hasBrightness = false
	s.brightness = 0
	s.hasVolume = false
	s.lanVolume = false
	s.ddcVolume = false
	s.ddcVolumePct = 0
	s.ddcInputID = 0
	s.ddcInputOK = false
	s.input = 0
	s.inputVerified = false
	s.muted = false
	s.volume = 0
	s.returnTo = 0
	s.deviceVolume = 0
	s.deviceMaxVolume = 0
	s.lastVolumeSync = time.Time{}
	s.lastDiscover = time.Time{}
	s.lastDDCRefresh = time.Time{}
	s.chasing = false
	s.detecting = false
	s.refreshingDDC = false
	s.detectGen++
	s.volumeGen++
	s.chaseGen++
	s.ddcVolumeGen++
	s.ddcBrightnessGen++
}

func (s *store) selectMonitor(m display.Monitor) {
	if m.Key() == s.monitor.Key() {
		return
	}
	if s.prefs != nil {
		if s.monitor.External && s.monitor.Key() != "" {
			s.prefs.syncToDisplay(s.monitor.Key())
		}
		s.prefs.SelectedMonitor = m.Key()
		if m.External && m.Key() != "" {
			s.prefs.loadForDisplay(m.Key())
		}
		s.savedSoftBrightness = s.prefs.SoftBrightness
		s.savedWarmth = s.prefs.Warmth
		s.savedInit = true
		s.markDirty()
		s.save()
	}
	s.resetMonitorChannels()

	s.refreshDisplay()
	display.ResetGammaBase()
	s.applyGamma()
	s.detect()
}

func (s *store) sleepDisplay() { _ = display.SleepNow() }

// MARK: Lifecycle

func (s *store) releaseModes() {
	for _, m := range s.modes {
		m.Release()
	}
	if s.hasCurrent {
		s.current.Release()
	}
	s.modes = nil
	s.cachedShowRates = nil
	s.cachedResolutions = nil
	s.current = display.Mode{}
	s.hasCurrent = false
}

func (s *store) refreshDisplay() {
	s.releaseModes()
	all := display.Monitors()
	s.monitors = all
	chosen := all[0]
	if s.prefs != nil && s.prefs.SelectedMonitor != "" {
		for _, m := range all {
			if m.Key() == s.prefs.SelectedMonitor {
				chosen = m
				break
			}
		}
	}
	s.monitor = chosen
	s.modes = s.monitor.Modes()
	s.current, s.hasCurrent = s.monitor.CurrentMode()
	s.updateDisplayCache()
}

func (s *store) shutdown() {
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
	if s.gammaTimer != nil {
		s.gammaTimer.Stop()
		s.gammaTimer = nil
	}
	if s.noticeTimer != nil {
		s.noticeTimer.Stop()
		s.noticeTimer = nil
	}
	if s.saveTimer != nil {
		s.saveTimer.Stop()
		s.saveTimer = nil
	}
	s.save()
	if s.restoreGamma != nil {
		s.restoreGamma()
	} else {
		display.RestoreGamma()
	}
	if s.ddc != nil {
		s.ddc.Close()
		s.ddc = nil
	}
	s.releaseModes()
}

func (s *store) restoreLastInput(sources []mitv.Source) {
	// Only restore on DDC/CI where hardware state is verifiable.
	// In LAN mode, avoid restoring stale last-clicked input as active state.
	if s.link != nil || s.prefs == nil {
		return
	}
	if s.input == 0 && s.prefs.LastInput != 0 {
		for _, src := range sources {
			if src.ID == s.prefs.LastInput {
				s.input = s.prefs.LastInput
				break
			}
		}
	}
}

func (s *store) updateDisplayCache() {
	s.captionStr = s.computeCaption()
	s.cachedResolutions = display.Resolutions(s.modes, s.current)

	rates := display.RefreshRates(s.modes, s.current)
	rate := 60
	if s.hasCurrent {
		rate = s.current.RefreshRate
	}

	// Deduplicate modes by refresh rate (one chip per frequency), stripping
	// native handles so cachedShowRates never aliases handles owned by s.modes.
	var unique []display.Mode
	seen := map[int]bool{}
	for _, m := range rates {
		if !seen[m.RefreshRate] {
			seen[m.RefreshRate] = true
			unique = append(unique, m.WithoutHandle())
		}
	}

	if len(unique) <= 4 {
		s.cachedShowRates = unique
		return
	}

	maxRate := unique[0].RefreshRate
	picked := map[int]bool{maxRate: true, rate: true}
	if seen[60] {
		picked[60] = true
	}

	standardTiers := []int{240, 180, 165, 160, 144, 120, 60}
	for _, tier := range standardTiers {
		if len(picked) >= 4 {
			break
		}
		if seen[tier] {
			picked[tier] = true
		}
	}
	for _, m := range unique {
		if len(picked) >= 4 {
			break
		}
		picked[m.RefreshRate] = true
	}

	var show []display.Mode
	for _, m := range unique {
		if picked[m.RefreshRate] {
			show = append(show, m)
		}
	}
	if len(show) == 0 {
		show = unique
	}
	s.cachedShowRates = show
}

func (s *store) computeCaption() string {
	parts := []string{}
	if s.monitor.Connection != "" {
		parts = append(parts, s.monitor.Connection)
	}
	if s.hasCurrent {
		parts = append(parts, fmt.Sprintf("%s @ %dHz", s.current.Title(), s.current.RefreshRate))
	} else {
		if label := display.SizeLabel(s.monitor.NativeSize(s.modes, s.current)); label != "" {
			parts = append(parts, label)
		}
		fastest := 0
		for _, m := range s.modes {
			fastest = max(fastest, m.RefreshRate)
		}
		if fastest > 0 {
			parts = append(parts, strconv.Itoa(fastest)+"Hz")
		}
	}
	if len(parts) == 0 {
		return tr("外接显示器", "External display")
	}
	return strings.Join(parts, " · ")
}

// displaysChanged follows plugging, mode changes and wake: macOS or ColorSync
// may have reset the hardware LUT, so invalidate the last-pushed cache and
// re-push the gamma table.
func (s *store) displaysChanged() {
	if s.closed {
		return
	}
	previous := s.monitor
	s.refreshDisplay()
	monitorChanged := s.monitor.Key() != previous.Key()
	if monitorChanged {
		if s.prefs != nil {
			if previous.External && previous.Key() != "" {
				s.prefs.syncToDisplay(previous.Key())
			}
			if s.monitor.External && s.monitor.Key() != "" {
				s.prefs.loadForDisplay(s.monitor.Key())
			}
			s.savedSoftBrightness = s.prefs.SoftBrightness
			s.savedWarmth = s.prefs.Warmth
			s.savedInit = true
		}
		s.resetMonitorChannels()
	}
	display.ResetGammaBase()
	s.applyGamma()
	if monitorChanged && s.monitor.External {
		s.probeDDC()
		s.connectWithScan(false)
	} else if s.monitor != previous {
		s.probeDDC()
		if s.link == nil && s.monitor.External {
			s.connectWithScan(false)
		}
	}
	if s.gammaTimer != nil {
		s.gammaTimer.Stop()
	}
	if s.prefs != nil && s.prefs.path != "" && !s.closed {
		s.gammaTimer = time.AfterFunc(600*time.Millisecond, func() {
			s.post(func() {
				display.ResetGammaBase()
				s.applyGamma()
			})
		})
	}
}

func (s *store) panelOpened() {
	if s.link == nil {
		s.connectWithScan(false)
	} else {
		s.readVolume()
	}
	s.refreshDDC()
}

// detect looks for every control channel again.
func (s *store) detect() {
	s.connectWithScan(true)
	s.probeDDC()
}

// detectingAny reports a channel still being looked for.
func (s *store) detectingAny() bool { return s.detecting || s.probingDDC }

func (s *store) toggleLaunchAtLogin() {
	if err := mygo.App.SetOpenAtLogin(!s.launchAtLogin); err != nil {
		s.setNotice(tr("登录项设置失败：", "Login item failed: ") + err.Error())
	}
	s.launchAtLogin = mygo.App.OpenAtLogin()
}

// setThemePreference saves the appearance the user picked.
func (s *store) setThemePreference(pref string) {
	if s.prefs == nil || s.prefs.Theme == pref {
		return
	}
	s.prefs.Theme = pref
	s.markDirty()
	s.save()
	if s.applyTheme != nil {
		s.applyTheme(themeSource(pref))
	}
}

// setLanguagePreference switches UI language live and persists the preference.
func (s *store) setLanguagePreference(pref string) {
	if s.prefs == nil || s.prefs.Language == pref {
		return
	}
	s.prefs.Language = pref
	applyLanguagePreference(pref, s.sysLocale)
	s.captionStr = s.computeCaption()
	for i := range s.controls {
		s.controls[i].name = controlName(s.controls[i].code, s.controls[i].name)
	}
	s.markDirty()
	s.save()
}

// applyCLIActions executes CLI control flags on the live store.
func (s *store) applyCLIActions(opts cliOptions) {
	if opts.brightness != nil {
		if s.hasBrightness {
			s.setBrightness(*opts.brightness)
		} else {
			s.prefs.SoftBrightness = *opts.brightness
			s.applyGamma()
		}
	}
	if opts.warmth != nil {
		s.prefs.Warmth = *opts.warmth
		s.applyGamma()
	}
	if opts.mute {
		s.toggleMute()
	} else if opts.volume != nil {
		s.setVolume(*opts.volume)
	}
	if opts.input != "" {
		s.selectInputBySpec(opts.input)
	}
	s.save()
}

func (s *store) save() {
	if s.saveTimer != nil {
		s.saveTimer.Stop()
		s.saveTimer = nil
	}
	if s.dirty && s.prefs != nil {
		if s.monitor.External && s.monitor.Key() != "" {
			s.prefs.syncToDisplay(s.monitor.Key())
		}
		if err := s.prefs.save(); err != nil {
			log.Printf("settings: %v", err)
			return
		}
		s.dirty = false
	}
}

// controlName localizes the picture-control labels from controlCatalog.
func controlName(code byte, fallback string) string {
	for _, c := range controlCatalog {
		if c.code == code {
			return tr(c.zh, c.en)
		}
	}
	return fallback
}
