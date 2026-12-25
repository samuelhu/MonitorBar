//go:build darwin

package display

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// SettingsURL opens the Displays pane of System Settings.
const SettingsURL = "x-apple.systempreferences:com.apple.Displays-Settings.extension"

type (
	handle     = uint32  // CGDirectDisplayID
	nativeMode = uintptr // CGDisplayModeRef, retained
)

var (
	cgGetActiveDisplayList             func(max uint32, ids *uint32, count *uint32) int32
	cgMainDisplayID                    func() uint32
	cgDisplayIsBuiltin                 func(id uint32) uint32
	cgDisplayIsAsleep                  func(id uint32) uint32
	cgDisplayVendorNumber              func(id uint32) uint32
	cgDisplayModelNumber               func(id uint32) uint32
	cgDisplaySerialNumber              func(id uint32) uint32
	cgDisplayUnitNumber                func(id uint32) uint32
	cgDisplayCopyAllDisplayModes       func(id uint32, options uintptr) uintptr
	cgDisplayCopyDisplayMode           func(id uint32) uintptr
	cgDisplayModeGetWidth              func(mode uintptr) uintptr
	cgDisplayModeGetHeight             func(mode uintptr) uintptr
	cgDisplayModeGetPixelWidth         func(mode uintptr) uintptr
	cgDisplayModeGetPixelHeight        func(mode uintptr) uintptr
	cgDisplayModeGetRefreshRate        func(mode uintptr) float64
	cgDisplayModeIsUsableForDesktopGUI func(mode uintptr) bool
	cgBeginDisplayConfiguration        func(config *uintptr) int32
	cgConfigureDisplayWithDisplayMode  func(config uintptr, id uint32, mode uintptr, options uintptr) int32
	cgCompleteDisplayConfiguration     func(config uintptr, option uint32) int32
	cgCancelDisplayConfiguration       func(config uintptr) int32
	cgDisplayGammaTableCapacity        func(id uint32) uint32
	cgGetDisplayTransferByTable        func(id, capacity uint32, r, g, b *float32, count *uint32) int32
	cgSetDisplayTransferByTable        func(id, size uint32, r, g, b *float32) int32
	cgDisplayRestoreColorSyncSettings  func()
	cgEventSourceSecondsSinceLast      func(state int32, eventType uint32) float64

	cfArrayGetCount           func(array uintptr) int
	cfArrayGetValueAtIndex    func(array uintptr, i int) uintptr
	cfRetain                  func(ref uintptr) uintptr
	cfRelease                 func(ref uintptr)
	cfDictionaryCreate        func(alloc uintptr, keys, values *uintptr, n int, keyCallbacks, valueCallbacks uintptr) uintptr
	cfDictionaryGetValue      func(dict, key uintptr) uintptr
	cfStringCreateWithCString func(alloc uintptr, s string, encoding uint32) uintptr
	cfStringGetCString        func(s uintptr, buf *byte, size int, encoding uint32) bool
	cfNumberGetValue          func(number uintptr, theType int32, valuePtr unsafe.Pointer) bool
	cfGetTypeID               func(ref uintptr) uintptr
	cfStringGetTypeID         func() uintptr
	cfDictionaryGetTypeID     func() uintptr
	cfNumberGetTypeID         func() uintptr

	ioServiceMatching               func(name string) uintptr
	ioServiceGetMatchingServices    func(port uint32, matching uintptr, iter *uint32) int32
	ioIteratorNext                  func(iter uint32) uint32
	ioObjectRelease                 func(obj uint32) int32
	ioRegistryEntryCreateCFProperty func(entry uint32, key, alloc uintptr, options uint32) uintptr
	ioRegistryEntrySearchCFProperty func(entry uint32, plane *byte, key, alloc uintptr, options uint32) uintptr

	modeOptions uintptr // {kCGDisplayShowDuplicateLowResolutionModes: true}, for HiDPI modes
	loadOnce    sync.Once
)

const (
	utf8Encoding            = 0x08000100
	cfNumberSInt64Type      = 4
	ioRegistrySearchParents = 3
)

func load() {
	loadOnce.Do(func() {
		lib := func(path string) uintptr {
			h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if err != nil {
				panic(err)
			}
			return h
		}
		cg := lib("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics")
		cf := lib("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation")
		io := lib("/System/Library/Frameworks/IOKit.framework/IOKit")
		lib("/System/Library/Frameworks/AppKit.framework/AppKit")
		for fn, name := range map[any]string{
			&cgGetActiveDisplayList: "CGGetActiveDisplayList", &cgMainDisplayID: "CGMainDisplayID",
			&cgDisplayIsBuiltin: "CGDisplayIsBuiltin", &cgDisplayIsAsleep: "CGDisplayIsAsleep",
			&cgDisplayVendorNumber: "CGDisplayVendorNumber", &cgDisplayModelNumber: "CGDisplayModelNumber",
			&cgDisplaySerialNumber: "CGDisplaySerialNumber", &cgDisplayUnitNumber: "CGDisplayUnitNumber",
			&cgDisplayCopyAllDisplayModes: "CGDisplayCopyAllDisplayModes", &cgDisplayCopyDisplayMode: "CGDisplayCopyDisplayMode",
			&cgDisplayModeGetWidth: "CGDisplayModeGetWidth", &cgDisplayModeGetHeight: "CGDisplayModeGetHeight",
			&cgDisplayModeGetPixelWidth: "CGDisplayModeGetPixelWidth", &cgDisplayModeGetPixelHeight: "CGDisplayModeGetPixelHeight",
			&cgDisplayModeGetRefreshRate: "CGDisplayModeGetRefreshRate", &cgDisplayModeIsUsableForDesktopGUI: "CGDisplayModeIsUsableForDesktopGUI",
			&cgBeginDisplayConfiguration: "CGBeginDisplayConfiguration", &cgConfigureDisplayWithDisplayMode: "CGConfigureDisplayWithDisplayMode",
			&cgCompleteDisplayConfiguration: "CGCompleteDisplayConfiguration", &cgCancelDisplayConfiguration: "CGCancelDisplayConfiguration",
			&cgDisplayGammaTableCapacity: "CGDisplayGammaTableCapacity",
			&cgGetDisplayTransferByTable: "CGGetDisplayTransferByTable", &cgSetDisplayTransferByTable: "CGSetDisplayTransferByTable",
			&cgDisplayRestoreColorSyncSettings: "CGDisplayRestoreColorSyncSettings", &cgEventSourceSecondsSinceLast: "CGEventSourceSecondsSinceLastEventType",
		} {
			purego.RegisterLibFunc(fn, cg, name)
		}
		for fn, name := range map[any]string{
			&cfArrayGetCount: "CFArrayGetCount", &cfArrayGetValueAtIndex: "CFArrayGetValueAtIndex",
			&cfRetain: "CFRetain", &cfRelease: "CFRelease", &cfDictionaryCreate: "CFDictionaryCreate",
			&cfDictionaryGetValue: "CFDictionaryGetValue", &cfStringCreateWithCString: "CFStringCreateWithCString",
			&cfStringGetCString: "CFStringGetCString", &cfNumberGetValue: "CFNumberGetValue",
			&cfGetTypeID: "CFGetTypeID", &cfStringGetTypeID: "CFStringGetTypeID",
			&cfDictionaryGetTypeID: "CFDictionaryGetTypeID", &cfNumberGetTypeID: "CFNumberGetTypeID",
		} {
			purego.RegisterLibFunc(fn, cf, name)
		}
		for fn, name := range map[any]string{
			&ioServiceMatching: "IOServiceMatching", &ioServiceGetMatchingServices: "IOServiceGetMatchingServices",
			&ioIteratorNext: "IOIteratorNext", &ioObjectRelease: "IOObjectRelease",
			&ioRegistryEntryCreateCFProperty: "IORegistryEntryCreateCFProperty",
			&ioRegistryEntrySearchCFProperty: "IORegistryEntrySearchCFProperty",
		} {
			purego.RegisterLibFunc(fn, io, name)
		}
		key := symbolValue(cg, "kCGDisplayShowDuplicateLowResolutionModes")
		yes := symbolValue(cf, "kCFBooleanTrue")
		keyCallbacks, _ := purego.Dlsym(cf, "kCFTypeDictionaryKeyCallBacks")
		valueCallbacks, _ := purego.Dlsym(cf, "kCFTypeDictionaryValueCallBacks")
		modeOptions = cfDictionaryCreate(0, &key, &yes, 1, keyCallbacks, valueCallbacks)
	})
}

// symbolValue reads a global pointer variable such as kCFBooleanTrue.
func symbolValue(lib uintptr, name string) uintptr {
	addr, err := purego.Dlsym(lib, name)
	if err != nil {
		panic(err)
	}
	return **(**uintptr)(unsafe.Pointer(&addr))
}

// Monitors returns all external displays in system order, or the main display
// when no external display is attached.
func Monitors() []Monitor {
	load()
	var ids [16]uint32
	var n uint32
	cgGetActiveDisplayList(uint32(len(ids)), &ids[0], &n)

	ports := externalPortDescriptions()
	var externals []Monitor
	for _, d := range ids[:n] {
		if cgDisplayIsBuiltin(d) == 0 {
			idx := len(externals)
			conn := ""
			if idx < len(ports) {
				conn = ports[idx]
			}
			externals = append(externals, buildMonitor(d, conn, true, idx))
		}
	}
	if len(externals) > 0 {
		return externals
	}
	mainID := cgMainDisplayID()
	return []Monitor{buildMonitor(mainID, "", cgDisplayIsBuiltin(mainID) == 0, 0)}
}

// Target returns the first external display, or the main one.
func Target() Monitor {
	return Monitors()[0]
}

func buildMonitor(id uint32, conn string, external bool, idx int) Monitor {
	vendor := cgDisplayVendorNumber(id)
	model := cgDisplayModelNumber(id)
	serial := cgDisplaySerialNumber(id)
	unit := cgDisplayUnitNumber(id)
	return Monitor{
		Name:       screenName(id),
		Connection: conn,
		ID:         fmt.Sprintf("%04x-%04x-%08x-%d", vendor, model, serial, unit),
		External:   external,
		Index:      idx,
		vendor:     vendor,
		model:      model,
		serial:     serial,
		handle:     id,
	}
}

var (
	selScreens           objc.SEL
	selDeviceDescription objc.SEL
	selObjectForKey      objc.SEL
	selUnsignedIntValue  objc.SEL
	selLocalizedName     objc.SEL
	selUTF8String        objc.SEL
	selCount             objc.SEL
	selObjectAtIndex     objc.SEL
	selStringWithUTF8    objc.SEL
	selAlloc             objc.SEL
	selInit              objc.SEL
	selDrain             objc.SEL
	selRetainObjc        objc.SEL
	nsScreenNumberKey    objc.ID
	selInitOnce          sync.Once
)

func initSelectors() {
	selInitOnce.Do(func() {
		selScreens = objc.RegisterName("screens")
		selDeviceDescription = objc.RegisterName("deviceDescription")
		selObjectForKey = objc.RegisterName("objectForKey:")
		selUnsignedIntValue = objc.RegisterName("unsignedIntValue")
		selLocalizedName = objc.RegisterName("localizedName")
		selUTF8String = objc.RegisterName("UTF8String")
		selCount = objc.RegisterName("count")
		selObjectAtIndex = objc.RegisterName("objectAtIndex:")
		selStringWithUTF8 = objc.RegisterName("stringWithUTF8String:")
		selAlloc = objc.RegisterName("alloc")
		selInit = objc.RegisterName("init")
		selDrain = objc.RegisterName("drain")
		selRetainObjc = objc.RegisterName("retain")

		pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(selAlloc).Send(selInit)
		key := objc.ID(objc.GetClass("NSString")).Send(selStringWithUTF8, "NSScreenNumber")
		if key != 0 {
			nsScreenNumberKey = key.Send(selRetainObjc)
		}
		if pool != 0 {
			pool.Send(selDrain)
		}
	})
}

// screenName asks NSScreen for the display's localized name inside an
// NSAutoreleasePool so CLI callers (--probe) never leak autoreleased objects.
func screenName(id uint32) string {
	initSelectors()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(selAlloc).Send(selInit)
	if pool != 0 {
		defer pool.Send(selDrain)
	}
	screens := objc.ID(objc.GetClass("NSScreen")).Send(selScreens)
	if screens == 0 || nsScreenNumberKey == 0 {
		return "Display"
	}
	for i := range objc.Send[uint64](screens, selCount) {
		screen := screens.Send(selObjectAtIndex, i)
		number := screen.Send(selDeviceDescription).Send(selObjectForKey, nsScreenNumberKey)
		if number != 0 && objc.Send[uint32](number, selUnsignedIntValue) == id {
			return cString(objc.Send[*byte](screen.Send(selLocalizedName), selUTF8String))
		}
	}
	return "Display"
}

// externalPortDescriptions reads active external port cable types ("HDMI",
// "DisplayPort", "USB-C") from IOKit in enumeration order.
func externalPortDescriptions() []string {
	var iter uint32
	if ioServiceGetMatchingServices(0, ioServiceMatching("IOPortTransportStateDisplayPort"), &iter) != 0 {
		return nil
	}
	defer ioObjectRelease(iter)
	metadata := cfStringCreateWithCString(0, "Metadata", utf8Encoding)
	defer cfRelease(metadata)
	field := cfStringCreateWithCString(0, "DFP Type Description", utf8Encoding)
	defer cfRelease(field)
	var out []string
	for entry := ioIteratorNext(iter); entry != 0; entry = ioIteratorNext(iter) {
		dict := ioRegistryEntryCreateCFProperty(entry, metadata, 0, 0)
		ioObjectRelease(entry)
		if dict == 0 {
			continue
		}
		if cfGetTypeID(dict) == cfDictionaryGetTypeID() {
			if value := goCFString(cfDictionaryGetValue(dict, field)); value != "" {
				out = append(out, value)
			}
		}
		cfRelease(dict)
	}
	return out
}

func goCFInt(ref uintptr) (int64, bool) {
	if ref == 0 || cfGetTypeID(ref) != cfNumberGetTypeID() {
		return 0, false
	}
	var v int64
	if !cfNumberGetValue(ref, cfNumberSInt64Type, unsafe.Pointer(&v)) {
		return 0, false
	}
	return v, true
}

func (m Monitor) Modes() []Mode {
	load()
	array := cgDisplayCopyAllDisplayModes(m.handle, modeOptions)
	if array == 0 {
		return nil
	}
	defer cfRelease(array)
	var modes []Mode
	for i := range cfArrayGetCount(array) {
		ref := cfArrayGetValueAtIndex(array, i)
		if cgDisplayModeIsUsableForDesktopGUI(ref) {
			modes = append(modes, newMode(cfRetain(ref)))
		}
	}
	return dedupe(modes)
}

func (m Monitor) CurrentMode() (Mode, bool) {
	load()
	ref := cgDisplayCopyDisplayMode(m.handle)
	if ref == 0 {
		return Mode{}, false
	}
	defer cfRelease(ref)
	return newMode(ref).WithoutHandle(), true
}

func newMode(ref uintptr) Mode {
	if ref == 0 {
		return Mode{}
	}
	rawRate := cgDisplayModeGetRefreshRate(ref)
	vrr := rawRate == 0
	rate := int(rawRate + 0.5)
	if rate == 0 {
		rate = 60
	}
	w, h := int(cgDisplayModeGetWidth(ref)), int(cgDisplayModeGetHeight(ref))
	pw, ph := int(cgDisplayModeGetPixelWidth(ref)), int(cgDisplayModeGetPixelHeight(ref))
	sizeKey := fmt.Sprintf("%dx%d@%v", w, h, pw > w)
	id := fmt.Sprintf("%s/%d", sizeKey, rate)
	if vrr {
		id = fmt.Sprintf("%s/%d-vrr", sizeKey, rate)
	}
	return Mode{
		Width: w, Height: h,
		PixelWidth: pw, PixelHeight: ph,
		RefreshRate: rate,
		VRR:         vrr,
		sizeKey:     sizeKey,
		id:          id,
		native:      ref,
	}
}

// Release frees the retained native CGDisplayModeRef.
func (m Mode) Release() {
	if m.native != 0 {
		cfRelease(m.native)
	}
}

func (m Monitor) Apply(mode Mode) error {
	load()
	if mode.native == 0 {
		return errors.New("display: invalid mode handle")
	}
	var config uintptr
	if cgBeginDisplayConfiguration(&config) != 0 {
		return errors.New("display: cannot begin configuration")
	}
	if cgConfigureDisplayWithDisplayMode(config, m.handle, mode.native, 0) != 0 {
		cgCancelDisplayConfiguration(config)
		return errors.New("display: the display refused the mode")
	}
	if cgCompleteDisplayConfiguration(config, 2 /* kCGConfigurePermanently */) != 0 {
		return errors.New("display: the display refused the mode")
	}
	return nil
}

var (
	gammaMu        sync.Mutex
	gammaMonitor   uint32       // display handle gammaBase was captured from
	gammaBase      [3][]float32 // the ColorSync curve, captured before the first change
	gammaBuf       [3][]float32 // reusable buffer to avoid allocations during slider dragging
	lastPushed     [3][]float32 // exact float32 table sent to WindowServer on latest write
	lastEffective  [3][]float32 // post-quantization LUT read back after slider motion settles
	gammaReadTimer *time.Timer
	gammaGen       uint64
	gammaApplied   bool // true while a custom gamma table is active
	verifyLUT      bool // set by ResetGammaBase to check if ColorSync replaced the LUT
	lastBrightness = -1.0
	lastWarmth     = -999.0
)

// SetGamma dims and warms the picture through the gamma table. macOS resets
// it when the app quits.
func (m Monitor) SetGamma(brightness, warmth float64) error {
	load()
	if neutral(brightness, warmth) {
		RestoreGamma()
		return nil
	}
	gammaMu.Lock()
	defer gammaMu.Unlock()

	capacity := cgDisplayGammaTableCapacity(m.handle)
	if capacity == 0 {
		return errors.New("display: gamma table unsupported")
	}

	// Skip redundant system calls if setting and LUT capacity haven't changed on the same monitor.
	if !verifyLUT && gammaBase[0] != nil && gammaMonitor == m.handle && int(capacity) == len(gammaBase[0]) && brightness == lastBrightness && warmth == lastWarmth {
		return nil
	}

	if gammaBase[0] == nil || gammaMonitor != m.handle || int(capacity) != len(gammaBase[0]) || !gammaApplied {
		if gammaApplied {
			if gammaMonitor != m.handle && len(gammaBase[0]) > 0 {
				// Restore the previous display's captured base table per-display
				// without flashing other screens via global cgDisplayRestoreColorSyncSettings.
				oldN := uint32(len(gammaBase[0]))
				if cgSetDisplayTransferByTable(gammaMonitor, oldN, &gammaBase[0][0], &gammaBase[1][0], &gammaBase[2][0]) != 0 {
					// The old handle may be gone or its LUT capacity changed;
					// fall back to the global restore rather than leave it tinted.
					cgDisplayRestoreColorSyncSettings()
				}
			} else {
				cgDisplayRestoreColorSyncSettings()
			}
			gammaApplied = false
			lastEffective = [3][]float32{}
			lastPushed = [3][]float32{}
		}
		r, g, b := make([]float32, capacity), make([]float32, capacity), make([]float32, capacity)
		var n uint32
		if cgGetDisplayTransferByTable(m.handle, capacity, &r[0], &g[0], &b[0], &n) != 0 || n == 0 {
			return errors.New("display: empty gamma table")
		}
		gammaBase = [3][]float32{r[:n], g[:n], b[:n]}
		gammaMonitor = m.handle
		verifyLUT = false
	} else if verifyLUT {
		verifyLUT = false
		if gammaApplied {
			ref := lastEffective
			eps := float32(1e-4)
			if len(ref[0]) != int(capacity) && len(lastPushed[0]) == int(capacity) {
				ref = lastPushed
				eps = 2e-3
			}
			if len(ref[0]) == int(capacity) {
				r, g, b := make([]float32, capacity), make([]float32, capacity), make([]float32, capacity)
				var n uint32
				if cgGetDisplayTransferByTable(m.handle, capacity, &r[0], &g[0], &b[0], &n) == 0 && int(n) == len(ref[0]) {
					cur := [3][]float32{r[:n], g[:n], b[:n]}
					if !lutMatches(cur, ref, eps) {
						gammaBase = cur
					}
				}
			}
		}
	}
	if len(gammaBase[0]) == 0 {
		return errors.New("display: no gamma table")
	}

	n := len(gammaBase[0])
	if len(gammaBuf[0]) != n {
		gammaBuf = [3][]float32{make([]float32, n), make([]float32, n), make([]float32, n)}
	}
	if len(lastPushed[0]) != n {
		lastPushed = [3][]float32{make([]float32, n), make([]float32, n), make([]float32, n)}
	}

	gr, gg, gb := gains(brightness, warmth)
	gainsArr := [3]float32{float32(gr), float32(gg), float32(gb)}
	for i := 0; i < 3; i++ {
		gain := gainsArr[i]
		baseChan := gammaBase[i]
		bufChan := gammaBuf[i]
		for j := 0; j < n; j++ {
			bufChan[j] = baseChan[j] * gain
		}
		copy(lastPushed[i], bufChan)
	}

	if cgSetDisplayTransferByTable(m.handle, uint32(n), &gammaBuf[0][0], &gammaBuf[1][0], &gammaBuf[2][0]) != 0 {
		return errors.New("display: the gamma table was refused")
	}

	lastEffective = [3][]float32{}
	gammaGen++
	gen := gammaGen
	targetHandle := m.handle
	if gammaReadTimer != nil {
		gammaReadTimer.Stop()
	}
	gammaReadTimer = time.AfterFunc(200*time.Millisecond, func() {
		captureEffectiveLUT(targetHandle, n, gen)
	})

	gammaApplied = true
	lastBrightness = brightness
	lastWarmth = warmth
	return nil
}

func captureEffectiveLUT(target uint32, n int, gen uint64) {
	gammaMu.Lock()
	defer gammaMu.Unlock()
	if !gammaApplied || gammaMonitor != target || gammaGen != gen || verifyLUT {
		return
	}
	if len(lastEffective[0]) != n {
		lastEffective = [3][]float32{make([]float32, n), make([]float32, n), make([]float32, n)}
	}
	var effN uint32
	if cgGetDisplayTransferByTable(target, uint32(n), &lastEffective[0][0], &lastEffective[1][0], &lastEffective[2][0], &effN) != 0 || int(effN) != n {
		lastEffective = [3][]float32{}
	}
}

// RestoreGamma puts the ColorSync curves back.
func RestoreGamma() {
	load()
	gammaMu.Lock()
	wasApplied := gammaApplied
	gammaApplied = false
	verifyLUT = false
	gammaGen++
	if gammaReadTimer != nil {
		gammaReadTimer.Stop()
		gammaReadTimer = nil
	}
	lastEffective = [3][]float32{}
	lastPushed = [3][]float32{}
	lastBrightness, lastWarmth = 1.0, 0.0
	gammaMu.Unlock()
	if wasApplied {
		cgDisplayRestoreColorSyncSettings()
	}
}

// ResetGammaBase invalidates the last-pushed brightness/warmth cache and flags
// the next SetGamma call to check whether ColorSync replaced the LUT, pushing
// the transfer table again without flashing via cgDisplayRestoreColorSyncSettings.
func ResetGammaBase() {
	gammaMu.Lock()
	verifyLUT = true
	lastBrightness = -1.0
	lastWarmth = -999.0
	gammaMu.Unlock()
}

func (m Monitor) Asleep() bool {
	load()
	return cgDisplayIsAsleep(m.handle) != 0
}

// IdleSeconds is the time since the last keyboard or mouse input.
func IdleSeconds() float64 {
	load()
	return cgEventSourceSecondsSinceLast(1 /* combined session */, 0xFFFFFFFF /* any input */)
}

// SleepNow turns the displays off until the next input.
func SleepNow() error {
	cmd := exec.Command("/usr/bin/pmset", "displaysleepnow")
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

var (
	outsideWatchMu   sync.Mutex
	outsideClickFn   func()
	outsideWatchOnce sync.Once
	outsideMonitor   objc.ID
)

// WatchOutsideClicks calls fn whenever a mouse button is pressed outside the
// application on macOS, allowing a non-activating, non-key flyout to dismiss
// when clicking elsewhere without stealing key-window focus from the active app.
func WatchOutsideClicks(fn func()) {
	load()
	outsideWatchMu.Lock()
	outsideClickFn = fn
	outsideWatchMu.Unlock()
	outsideWatchOnce.Do(func() {
		const mask = 1<<1 | 1<<3 | 1<<25 // NSEventMaskLeftMouseDown | RightMouseDown | OtherMouseDown
		selAdd := objc.RegisterName("addGlobalMonitorForEventsMatchingMask:handler:")
		selRetain := objc.RegisterName("retain")
		blk := objc.NewBlock(func(_ objc.Block, _ objc.ID) {
			outsideWatchMu.Lock()
			cb := outsideClickFn
			outsideWatchMu.Unlock()
			if cb != nil {
				cb()
			}
		})
		mon := objc.ID(objc.GetClass("NSEvent")).Send(selAdd, uintptr(mask), uintptr(blk))
		if mon != 0 {
			outsideMonitor = mon.Send(selRetain)
		}
	})
}

func goCFString(ref uintptr) string {
	if ref == 0 || cfGetTypeID(ref) != cfStringGetTypeID() {
		return ""
	}
	buf := make([]byte, 256)
	if !cfStringGetCString(ref, &buf[0], len(buf), utf8Encoding) {
		return ""
	}
	return cString(&buf[0])
}

func cString(p *byte) string {
	if p == nil {
		return ""
	}
	var b []byte
	const maxCStringLen = 4096
	for ptr := unsafe.Pointer(p); *(*byte)(ptr) != 0; ptr = unsafe.Add(ptr, 1) {
		b = append(b, *(*byte)(ptr))
		if len(b) >= maxCStringLen {
			break
		}
	}
	return string(b)
}
