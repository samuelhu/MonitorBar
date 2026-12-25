package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

// content is the panel body: scene presets, picture, output and routing.

func (p *panel) overview(c *ui.Context) {
	s := p.s
	p.scenes(c)
	p.picture(c)
	if s.hasVolume {
		p.volume(c)
	}
	p.routing(c)
	p.ddcControls(c)
}

// scenes is the hero row: three presets, applied in one click and customizable
// via right-click.
func (p *panel) scenes(c *ui.Context) {
	s := p.s
	sk := skinOf(c)
	groupLabel(c, tr("场景", "Scenes"), tr("舒适起点", "Starting points"))
	ui.Row(c).Gap(6).Children(func() {
		for i, sc := range s.sceneList() {
			active := s.isActive(sc)
			e := chip(c.Key(sc.name), active).Grow(1).Height(50).Gap(3).Tooltip(sceneTooltip(sc))
			e.Children(func() {
				icColor := sk.muted
				if active {
					icColor = sk.accentInk
				}
				icon(c, sc.icon).FontSize(15).TextColor(icColor)
				ui.Text(c, sc.name).FontSize(textBody).FontWeight(weightSemibold).LetterSpacing(-0.1)
			})
			if e.RightClicked() {
				s.saveScenePreset(i)
			} else if e.Clicked() {
				s.apply(sc)
			}
		}
	})
}

func sceneTooltip(sc scene) string {
	hint := tr(" · 右键保存当前设置", " · Right-click to save current")
	if sc.keepBrightness {
		return fmt.Sprintf(tr("保持当前亮度 · 冷暖 %d%%", "Keep brightness · Warmth %d%%"), int(sc.warmth)) + hint
	}
	return fmt.Sprintf(tr("亮度 %d%% · 冷暖 %d%%", "Brightness %d%% · Warmth %d%%"), int(sc.brightness), int(sc.warmth)) + hint
}

// picture groups the two software/hardware picture sliders.
func (p *panel) picture(c *ui.Context) {
	s := p.s
	groupLabel(c, tr("画面", "Picture"), s.pictureNote())
	card(c, func() {
		if s.hasBrightness {
			if (sliderRow{key: "backlight", title: tr("亮度", "Brightness"), icon: "sun",
				value: &s.brightness, lo: 0, hi: 100, step: 5, unit: "%"}).show(c) {
				s.setBrightness(s.brightness)
			}
		} else if (sliderRow{key: "brightness", title: tr("亮度", "Brightness"), icon: "sun",
			value: &s.prefs.SoftBrightness, lo: 0, hi: 100, step: 5, unit: "%"}).show(c) {
			s.applyGamma()
		}
		p.warmthRow(c)
	})
}

func (p *panel) warmthRow(c *ui.Context) {
	s := p.s
	if (sliderRow{key: "warmth", title: tr("冷暖", "Warmth"), icon: "thermometer",
		value: &s.prefs.Warmth, lo: 0, hi: 100, step: 5, magneticZero: true,
		unit: "%"}).show(c) {
		s.applyGamma()
	}
}

func (p *panel) volume(c *ui.Context) {
	s := p.s
	groupLabel(c, tr("音量", "Volume"), muteNote(s))
	card(c, func() {
		volumeIcon := "volume"
		if s.muted {
			volumeIcon = "volume-x"
		}
		if (sliderRow{
			key:     "volume",
			title:   tr("显示器音量", "Monitor volume"),
			icon:    volumeIcon,
			value:   &s.volume,
			lo:      0,
			hi:      100,
			step:    s.volumeStep(),
			unit:    "%",
			onMute:  s.toggleMute,
			isMuted: s.muted,
		}).show(c) {
			s.setVolume(s.volume)
		}
	})
}

func muteNote(s *store) string {
	if s.muted {
		if s.returnTo > 0 {
			return fmt.Sprintf(tr("已静音 · 原音量 %d%%", "Muted · was %d%%"), int(s.returnTo))
		}
		return tr("已静音", "Muted")
	}
	return ""
}

// routing is where the signal comes from and how fast it draws.
func (p *panel) routing(c *ui.Context) {
	s := p.s
	if sources := s.sources(); len(sources) > 0 {
		hostID := s.hostInput()
		groupLabel(c, tr("输入源", "Input"), s.inputNoteFor(hostID))
		card(c, func() {
			chips := func() {
				for _, src := range sources {
					label := formatSourceName(src.Name)
					isHost := (src.ID == hostID)
					// Only highlight if verified from hardware telemetry (DDC/CI VCP 0x60).
					// In LAN mode, chips act as quick switch triggers without fake radio lock.
					selected := s.inputVerified && (s.input == src.ID)
					clicked, rightClicked := chipSource(c.Key(src.ID), label, isHost, selected)
					if rightClicked {
						s.setHostInput(src.ID)
					} else if clicked {
						s.selectInput(src)
					}
				}
			}
			if len(sources) <= 4 {
				ui.Row(c).Gap(6).Children(chips)
			} else {
				ui.Grid(c).Columns(4).Gap(6).Children(chips)
			}
		})
	}
	p.refreshRates(c)
}

func chipSource(c *ui.Context, label string, isHost, selected bool) (clicked bool, rightClicked bool) {
	sk := skinOf(c)
	e := chip(c, selected).Grow(1).Height(32).
		Tooltip(tr("点击向显示器发送切换指令 · 右键设为本机连接", "Click to switch input · Right-click to set as host"))
	if isHost && !selected {
		e.Border(0.8, sk.hostBorder)
	}
	weight := weightMedium
	if selected || isHost {
		weight = weightSemibold
	}
	e.Children(func() {
		ui.Row(c).Gap(5).Center().Children(func() {
			if selected {
				ui.Box(c).Size(5, 5).Radius(2.5).Background(sk.accent)
			}
			ui.Text(c, label).FontSize(textBody).FontWeight(weight).LetterSpacing(-0.1).SingleLine()
		})
	})
	return e.Clicked(), e.RightClicked()
}

func formatSourceName(name string) string {
	if strings.HasPrefix(name, "HDMI") && len(name) > 4 && name[4] >= '0' && name[4] <= '9' {
		return "HDMI " + name[4:]
	}
	if strings.HasPrefix(name, "DP") && len(name) > 2 && name[2] >= '0' && name[2] <= '9' {
		return "DP " + name[2:]
	}
	return name
}

func (p *panel) refreshRates(c *ui.Context) {
	s := p.s
	rate := 60
	if s.hasCurrent {
		rate = s.current.RefreshRate
	}
	displayRates := s.cachedShowRates
	if len(displayRates) > 1 {
		groupLabel(c, tr("刷新率", "Refresh rate"), strconv.Itoa(rate)+" Hz")
		var chosen *int
		card(c, func() {
			ui.Row(c).Gap(6).Children(func() {
				for i, m := range displayRates {
					if chipText(c.Key(m.ID()), strconv.Itoa(m.RefreshRate)+" Hz", m.RefreshRate == rate) {
						idx := i
						chosen = &idx
					}
				}
			})
		})
		if chosen != nil {
			s.applyMode(displayRates[*chosen])
		}
	}
}

func (p *panel) ddcControls(c *ui.Context) {
	s := p.s
	if len(s.controls) == 0 {
		return
	}
	groupLabel(c, tr("显示器", "Monitor"), "DDC/CI")
	card(c, func() {
		for i := range s.controls {
			ctl := &s.controls[i]
			if (sliderRow{key: "ddc-" + strconv.Itoa(int(ctl.code)), title: ctl.name, icon: "sliders",
				value: &ctl.value, lo: 0, hi: float64(ctl.max), step: 1}).show(c) {
				s.setControl(i)
			}
		}
	})
}
