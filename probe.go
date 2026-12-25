package main

import (
	"context"
	"fmt"
	"time"

	"monitorbar/internal/display"
	"monitorbar/internal/mitv"
)

// probe prints what the app can see and control, without UI (--probe).
func probe() {
	prefs := loadSettings()
	applyLanguagePreference(prefs.Language, systemLocale())

	monitors := display.Monitors()
	if len(monitors) > 1 {
		fmt.Printf(tr("检测到 %d 台外接显示器:\n", "Detected %d external displays:\n"), len(monitors))
	}
	for i, m := range monitors {
		if len(monitors) > 1 {
			fmt.Printf("--- [%d] ---\n", i+1)
		}
		fmt.Printf(tr("显示器: %s  接口: %s  标识: %s\n", "Display: %s  Connection: %s  ID: %s\n"),
			m.Name, or(m.Connection, tr("未知", "unknown")), m.Key())
		probeSingleDisplay(m)
	}

	start := time.Now()
	host := prefs.NetworkHost
	link := mitv.New(host)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	name, err := link.DeviceNameContext(ctx)
	var preSources []mitv.Source
	if host == "" || err != nil || !link.IsMonitorContext(ctx) {
		host, preSources, err = mitv.DiscoverMonitorContext(ctx)
		if err != nil {
			fmt.Println(tr("局域网: 未发现澎湃 OS 显示器", "LAN: no HyperOS display found"))
			return
		}
		link = mitv.New(host)
		name, _ = link.DeviceNameContext(ctx)
	}
	fmt.Printf(tr("局域网: %s @ %s（%.2fs）\n", "LAN: %s @ %s (%.2fs)\n"), name, host, time.Since(start).Seconds())
	sources := preSources
	if len(sources) == 0 {
		sources, _ = link.SourcesContext(ctx)
	}
	if len(sources) > 0 {
		fmt.Print(tr("信号源:", "Inputs:"))
		for _, s := range sources {
			fmt.Printf(" %s=%d", s.Name, s.ID)
		}
		fmt.Println()
	}
	if v, err := link.VolumeContext(ctx); err == nil {
		fmt.Printf(tr("音量: %d\n", "Volume: %d\n"), v)
	}
}

func probeSingleDisplay(m display.Monitor) {
	current, ok := m.CurrentMode()
	if ok {
		defer current.Release()
		hidpi := ""
		if current.HiDPI() {
			hidpi = " HiDPI"
		}
		vrr := ""
		if current.VRR {
			vrr = " VRR"
		}
		fmt.Printf(tr("当前模式: %s%s %dHz%s\n", "Current mode: %s%s %dHz%s\n"), current.Title(), hidpi, current.RefreshRate, vrr)
	}
	modes := m.Modes()
	defer func() {
		for _, mode := range modes {
			mode.Release()
		}
	}()
	w, h := m.NativeSize(modes, current)
	fmt.Printf(tr("原生分辨率: %d × %d（%s）\n", "Native resolution: %d × %d (%s)\n"), w, h, display.SizeLabel(w, h))
	fmt.Printf(tr("可用模式: %d 个  亮屏: %v  空闲: %.0f 秒\n", "Modes: %d  Awake: %v  Idle: %.0fs\n"), len(modes), !m.Asleep(), display.IdleSeconds())

	if d, err := m.OpenDDC(); err != nil {
		fmt.Println(tr("DDC/CI: 显示器未响应", "DDC/CI: no answer"))
	} else {
		initial := d.TakeInitial()
		for _, v := range []struct {
			code byte
			name string
		}{
			{display.VCPBrightness, tr("亮度", "Brightness")},
			{display.VCPContrast, tr("对比度", "Contrast")},
			{display.VCPVolume, tr("音量", "Volume")},
			{display.VCPInput, tr("输入源", "Input")},
		} {
			if pair, cached := initial[v.code]; cached {
				fmt.Printf("DDC/CI %s: %d / %d\n", v.name, pair[0], pair[1])
			} else if cur, maxVal, ok := d.Get(v.code); ok {
				fmt.Printf("DDC/CI %s: %d / %d\n", v.name, cur, maxVal)
			}
		}
		caps := d.Capabilities()
		fmt.Println(tr("DDC/CI 能力:", "DDC/CI capabilities:"), or(caps, tr("（未提供）", "(none)")))
		if ids := display.ParseCapabilities(caps)[display.VCPInput]; len(ids) > 0 {
			fmt.Print(tr("DDC/CI 输入源列表:", "DDC/CI inputs:"))
			for _, id := range ids {
				fmt.Printf(" %s=0x%02X", display.InputNameFor(m.Name, id), id)
			}
			fmt.Println()
		}
		d.Close()
	}
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
