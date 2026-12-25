// Package display reads and changes the target monitor through macOS: its
// modes, its gamma table and whether it is lit. display_darwin.go implements
// Monitors, Target and the Monitor methods.
package display

import (
	"fmt"
	"slices"
)

// Monitor is the display the app manages.
type Monitor struct {
	Name       string // e.g. "Mi Monitor"
	Connection string // e.g. "HDMI", or "" when unknown
	ID         string // stable hardware identifier when available
	External   bool   // true for external displays, false for built-in panels
	Index      int    // 0-based index among active external displays
	vendor     uint32
	model      uint32
	serial     uint32
	handle     handle
}

// Key returns a stable identifier suitable for per-display settings storage.
func (m Monitor) Key() string {
	if m.ID != "" {
		return m.ID
	}
	if m.Name != "" {
		return m.Name
	}
	return "default"
}

// NativeSize is the panel's own resolution: the largest mode drawn 1:1, as
// HiDPI modes draw more pixels than the panel has. The current mode wins if
// it is larger (virtual displays of remote desktops can report a smaller
// native size than the mode in use).
func (m Monitor) NativeSize(modes []Mode, current Mode) (w, h int) {
	for _, mode := range modes {
		if !mode.HiDPI() && mode.PixelWidth > w {
			w, h = mode.PixelWidth, mode.PixelHeight
		}
	}
	if !current.HiDPI() && current.PixelWidth > w {
		w, h = current.PixelWidth, current.PixelHeight
	}
	return w, h
}

// SizeLabel names a resolution the way monitors are sold: "4K", "2K".
func SizeLabel(w, h int) string {
	switch {
	case w >= 5120:
		return "5K"
	case w >= 3840:
		return "4K"
	case h >= 1440:
		return "2K"
	case h > 0:
		return fmt.Sprintf("%dp", h)
	}
	return ""
}

// Mode is a resolution and refresh rate the monitor can show.
type Mode struct {
	Width, Height           int // the size the desktop uses (points on macOS)
	PixelWidth, PixelHeight int // the size drawn
	RefreshRate             int
	VRR                     bool // true when OS reports variable/0 refresh rate
	sizeKey                 string
	id                      string
	native                  nativeMode
}

func (m Mode) HiDPI() bool { return m.PixelWidth > m.Width }

// SizeKey identifies the resolution, whatever the refresh rate.
func (m Mode) SizeKey() string {
	if m.sizeKey != "" {
		return m.sizeKey
	}
	return fmt.Sprintf("%dx%d@%v", m.Width, m.Height, m.HiDPI())
}

func (m Mode) ID() string {
	if m.id != "" {
		return m.id
	}
	if m.VRR {
		return fmt.Sprintf("%s/%d-vrr", m.SizeKey(), m.RefreshRate)
	}
	return fmt.Sprintf("%s/%d", m.SizeKey(), m.RefreshRate)
}

func (m Mode) Title() string { return fmt.Sprintf("%d × %d", m.Width, m.Height) }

// WithoutHandle returns a copy of m with its platform-native handle cleared,
// so derived UI caches never alias or retain native handles owned by Modes().
func (m Mode) WithoutHandle() Mode {
	var zero nativeMode
	m.native = zero
	return m
}

// RefreshRates returns the modes of the resolution of current, fastest first,
// preferring fixed-rate modes ahead of VRR modes at the same nominal Hz so
// selecting "60 Hz" never inadvertently activates VRR when fixed 60 Hz exists.
func RefreshRates(modes []Mode, current Mode) []Mode {
	var out []Mode
	for _, m := range modes {
		if m.SizeKey() == current.SizeKey() {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b Mode) int {
		if a.RefreshRate != b.RefreshRate {
			return b.RefreshRate - a.RefreshRate
		}
		if a.VRR != b.VRR {
			if !a.VRR {
				return -1
			}
			return 1
		}
		return 0
	})
	return out
}

// Resolutions returns one representative desktop mode per distinct resolution
// tier (matching current.RefreshRate when available, else the highest fixed
// refresh rate at that resolution), ordered HiDPI tiers first from largest to
// smallest logical width (>= 1280), followed by native 1:1 tiers.
func Resolutions(modes []Mode, current Mode) []Mode {
	bySize := map[string]Mode{}
	for _, m := range modes {
		if m.Width < 1280 && m.SizeKey() != current.SizeKey() {
			continue
		}
		key := m.SizeKey()
		existing, ok := bySize[key]
		if !ok || betterResolutionRepresentative(m, existing, current.RefreshRate) {
			bySize[key] = m.WithoutHandle()
		}
	}
	var out []Mode
	for _, m := range bySize {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b Mode) int {
		if a.HiDPI() != b.HiDPI() {
			if a.HiDPI() {
				return -1
			}
			return 1
		}
		if a.Width != b.Width {
			return b.Width - a.Width
		}
		return b.Height - a.Height
	})
	return out
}

func betterResolutionRepresentative(candidate, existing Mode, targetRate int) bool {
	candMatches := candidate.RefreshRate == targetRate && !candidate.VRR
	existMatches := existing.RefreshRate == targetRate && !existing.VRR
	if candMatches != existMatches {
		return candMatches
	}
	if candidate.VRR != existing.VRR {
		return !candidate.VRR
	}
	return candidate.RefreshRate > existing.RefreshRate
}

// dedupe keeps the first mode of each ID: systems list the same mode once
// per pixel encoding. Duplicate native handles are released immediately.
func dedupe(modes []Mode) []Mode {
	seen := map[string]bool{}
	return slices.DeleteFunc(modes, func(m Mode) bool {
		if seen[m.ID()] {
			m.Release()
			return true
		}
		seen[m.ID()] = true
		return false
	})
}

// gains scales the color channels in gamma-encoded LUT space with a linear
// safe floor [0.12..1.0] so 0% never blacks out the display or creates a
// bottom dead zone: warmth in [0..1] follows a smooth Planckian-inspired
// locus (cutting green gently and blue more).
func gains(brightness, warmth float64) (r, g, b float64) {
	gain := max(0.0, min(brightness, 1.0))
	gain = 0.12 + 0.88*gain
	w := max(0.0, min(warmth, 1.0))
	green := 1 - (0.16*w + 0.06*w*w)
	blue := 1 - 0.55*w
	return gain, gain * green, gain * blue
}

// neutral reports settings that leave the display untouched.
func neutral(brightness, warmth float64) bool {
	return brightness >= 0.999 && warmth <= 0.001
}

// lutMatches reports whether two 3-channel LUTs have identical lengths and
// every entry differs by at most eps.
func lutMatches(a, b [3][]float32, eps float32) bool {
	n := len(a[0])
	if n == 0 || len(b[0]) != n {
		return false
	}
	for ch := 0; ch < 3; ch++ {
		if len(a[ch]) != n || len(b[ch]) != n {
			return false
		}
		ac, bc := a[ch], b[ch]
		for i := 0; i < n; i++ {
			diff := ac[i] - bc[i]
			if diff < -eps || diff > eps {
				return false
			}
		}
	}
	return true
}
