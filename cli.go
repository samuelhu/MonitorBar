package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"monitorbar/internal/display"
	"monitorbar/internal/mitv"
)

//go:embed mygo.json
var mygoManifest []byte

// appVersion is loaded from the embedded mygo.json (single source of truth).
var appVersion = loadAppVersion()

func loadAppVersion() string {
	var manifest struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(mygoManifest, &manifest); err == nil && manifest.Version != "" {
		return manifest.Version
	}
	return "dev"
}

// cliOptions represents parsed command-line flags.
type cliOptions struct {
	help        bool
	version     bool
	probe       bool
	show        bool
	toggle      bool
	mute        bool
	openAtLogin *bool
	brightness  *float64
	warmth      *float64
	volume      *float64
	input       string
}

func (o cliOptions) hasControlActions() bool {
	return o.brightness != nil || o.warmth != nil || o.volume != nil || o.mute || o.input != ""
}

// parseCLI validates command-line arguments without side effects.
func parseCLI(args []string) (cliOptions, error) {
	var opts cliOptions
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "" || strings.HasPrefix(arg, "-psn_") {
			// Ignore macOS LaunchServices process serial number flags.
			continue
		}
		name, val, hasEq := strings.Cut(arg, "=")
		nextVal := func(flag string) (string, error) {
			if hasEq {
				if strings.TrimSpace(val) == "" {
					return "", fmt.Errorf("missing value for %s", flag)
				}
				return strings.TrimSpace(val), nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("missing value for %s", flag)
			}
			i++
			return strings.TrimSpace(args[i]), nil
		}
		parsePercent := func(flag string) (*float64, error) {
			raw, err := nextVal(flag)
			if err != nil {
				return nil, err
			}
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
				return nil, fmt.Errorf("invalid %s %q: expected 0..100", flag, raw)
			}
			return &v, nil
		}

		switch name {
		case "-h", "--help":
			opts.help = true
		case "-v", "--version":
			opts.version = true
		case "--probe":
			opts.probe = true
		case "--show":
			opts.show = true
		case "--toggle":
			opts.toggle = true
		case "--mute":
			opts.mute = true
		case "--open-at-login":
			raw, err := nextVal("--open-at-login")
			if err != nil {
				return opts, fmt.Errorf("%w (expected 'on' or 'off')", err)
			}
			switch strings.ToLower(raw) {
			case "on", "true", "1":
				v := true
				opts.openAtLogin = &v
			case "off", "false", "0":
				v := false
				opts.openAtLogin = &v
			default:
				return opts, fmt.Errorf("invalid --open-at-login value %q: expected 'on' or 'off'", raw)
			}
		case "--brightness":
			p, err := parsePercent("--brightness")
			if err != nil {
				return opts, err
			}
			opts.brightness = p
		case "--warmth":
			p, err := parsePercent("--warmth")
			if err != nil {
				return opts, err
			}
			opts.warmth = p
		case "--volume":
			p, err := parsePercent("--volume")
			if err != nil {
				return opts, err
			}
			opts.volume = p
		case "--input":
			raw, err := nextVal("--input")
			if err != nil || raw == "" {
				return opts, fmt.Errorf("missing input port for --input (e.g. DP, 'HDMI 1', USB-C, or source ID)")
			}
			opts.input = raw
		default:
			return opts, fmt.Errorf("unknown flag %q", arg)
		}
	}
	return opts, nil
}

func usageText() string {
	return tr(
		`用法: MonitorBar [选项]

界面与系统:
  --show                   启动并打开菜单栏面板
  --toggle                 切换已运行实例的面板开关
  --open-at-login on|off   开启或关闭登录时启动并退出
  --probe                  检测显示器、DDC/CI 与局域网通道并退出

快捷控制（转发至已运行实例，或直接单次执行 — 适合盲切回本机或快捷键）:
  --input <接口>           切换输入源（如 DP、"HDMI 1"、USB-C、23、0x11）
  --brightness <0..100>    设置亮度百分比（优先硬件背光，否则软件调光）
  --warmth <0..100>        设置色温冷暖百分比
  --volume <0..100>        设置显示器音量百分比
  --mute                   切换静音 / 音量归零

其他:
  -v, --version            显示版本号
  -h, --help               显示此帮助信息`,
		`Usage: MonitorBar [options]

App & Diagnostics:
  --show                   Start (or focus) and open the menu bar panel
  --toggle                 Toggle the running instance's panel
  --open-at-login on|off   Enable or disable launch at login, then exit
  --probe                  Print detected displays, DDC/CI, and LAN status

Quick Control (forwarded to running app or executed directly for Shortcuts/KVM):
  --input <port>           Switch input (e.g. DP, "HDMI 1", USB-C, 23, 0x11)
  --brightness <0..100>    Set brightness % (hardware backlight or gamma)
  --warmth <0..100>        Set warmth %
  --volume <0..100>        Set monitor volume %
  --mute                   Mute monitor volume (or toggle when app is running)

General:
  -v, --version            Print version
  -h, --help               Show this help message`,
	)
}

// runHeadlessActions executes one-shot CLI control flags when MonitorBar is
// invoked from a script or hotkey without a running background instance.
func runHeadlessActions(opts cliOptions) error {
	prefs := loadSettings()
	applyLanguagePreference(prefs.Language, systemLocale())
	m := display.Target()
	if m.Key() != "" {
		prefs.loadForDisplay(m.Key())
	}

	var ddc *display.DDC
	if d, err := m.OpenDDC(); err == nil {
		ddc = d
		defer ddc.Close()
	}

	resolveLAN := func() (*mitv.Link, []mitv.Source) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if prefs.NetworkHost != "" {
			l := mitv.New(prefs.NetworkHost)
			if sources, err := l.SourcesContext(ctx); err == nil && len(sources) > 0 {
				return l, sources
			}
		}
		host, sources, err := mitv.DiscoverMonitorContext(ctx)
		if err != nil {
			return nil, nil
		}
		prefs.NetworkHost = host
		return mitv.New(host), sources
	}

	dirty := false
	if opts.brightness != nil || opts.warmth != nil {
		if opts.warmth != nil {
			prefs.Warmth = *opts.warmth
			dirty = true
		}
		usedDDC := false
		if opts.brightness != nil && ddc != nil {
			if _, maxVal, ok := ddc.Get(display.VCPBrightness); ok && maxVal > 0 {
				if !ddc.SetSync(display.VCPBrightness, int(math.Round(*opts.brightness/100*float64(maxVal)))) {
					return fmt.Errorf("%s", tr("写入 DDC/CI 亮度失败", "failed to write DDC/CI brightness"))
				}
				usedDDC = true
			}
		}
		if opts.brightness != nil && !usedDDC {
			prefs.SoftBrightness = *opts.brightness
			dirty = true
		}
		b := prefs.SoftBrightness / 100
		if usedDDC {
			b = 1
		}
		if err := m.SetGamma(b, prefs.Warmth/100); err != nil && !usedDDC {
			return err
		}
	}

	var link *mitv.Link
	var lanSources []mitv.Source
	if opts.input != "" || opts.volume != nil || opts.mute {
		link, lanSources = resolveLAN()
		if link != nil && link.Host != "" {
			dirty = true
		}
	}

	if opts.mute || opts.volume != nil {
		targetPct := 0.0
		if !opts.mute && opts.volume != nil {
			targetPct = *opts.volume
		}
		if link != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, _, _, err := link.StepVolumeContext(
				ctx,
				0,
				0,
				false,
				func() int { return int(math.Round(targetPct)) },
				mitv.StepVolumeOptions{StepDelay: -1, SettleDelay: -1},
			)
			cancel()
			if err != nil {
				return err
			}
		} else if ddc != nil {
			_, maxVal, ok := ddc.Get(display.VCPVolume)
			if !ok || maxVal <= 0 {
				maxVal = 100
			}
			if !ddc.SetSync(display.VCPVolume, int(math.Round(targetPct/100*float64(maxVal)))) {
				return fmt.Errorf("%s", tr("写入 DDC/CI 音量失败", "failed to write DDC/CI volume"))
			}
		} else {
			return fmt.Errorf("%s", tr("未找到可用的音量控制通道（局域网或 DDC/CI）", "no volume control channel available (LAN or DDC/CI)"))
		}
	}

	if opts.input != "" {
		if link != nil {
			src, ok := matchSourceSpec(lanSources, opts.input)
			if !ok {
				return fmt.Errorf("%s: %s", tr("未知局域网输入源", "unknown LAN input source"), opts.input)
			}
			if err := link.Select(src.ID); err != nil {
				return err
			}
		} else if ddc != nil {
			var ddcSources []mitv.Source
			for _, id := range display.ParseCapabilities(ddc.Capabilities())[display.VCPInput] {
				ddcSources = append(ddcSources, mitv.Source{ID: id, Name: display.InputNameFor(m.Name, id)})
			}
			src, ok := matchSourceSpec(ddcSources, opts.input)
			if !ok {
				return fmt.Errorf("%s: %s", tr("未知 DDC/CI 输入源", "unknown DDC/CI input source"), opts.input)
			}
			if !ddc.SetSync(display.VCPInput, src.ID) {
				return fmt.Errorf("%s", tr("写入 DDC/CI 输入源失败", "failed to write DDC/CI input"))
			}
			prefs.LastInput = src.ID
			dirty = true
		} else {
			return fmt.Errorf("%s", tr("未找到可用的输入源切换通道（局域网或 DDC/CI）", "no input switching channel available (LAN or DDC/CI)"))
		}
	}

	if dirty {
		if m.Key() != "" {
			prefs.syncToDisplay(m.Key())
		}
		_ = prefs.save()
	}
	return nil
}
