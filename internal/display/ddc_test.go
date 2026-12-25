package display

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseCapabilities(t *testing.T) {
	caps := "(prot(monitor)type(LCD)model(X)cmds(01 02 03 F3)vcp(02 04 10 12 14(05 08 0B) 60(0F 11 12 1B) 62 8D(01 02))mccs_ver(2.2))"
	got := ParseCapabilities(caps)
	if !slices.Equal(got[VCPInput], []int{0x0F, 0x11, 0x12, 0x1B}) {
		t.Errorf("inputs = %v", got[VCPInput])
	}
	if _, ok := got[VCPBrightness]; !ok {
		t.Error("brightness missing")
	}
	if !slices.Equal(ParseCapabilities("vcp(101260(0F11))")[VCPInput], []int{0x0F, 0x11}) {
		t.Error("unspaced string")
	}
	if ParseCapabilities("(prot(monitor))") != nil {
		t.Error("no vcp section should give nil")
	}
}

// fakeTransport records reads and writes, to check coalescing, lock splitting, and TakeInitial.
type fakeTransport struct {
	mu      sync.Mutex
	reads   int
	writes  [][2]int
	onRead  func()
	onWrite func()
	closed  bool
}

func (f *fakeTransport) read(code byte) (int, int, bool) {
	if f.onRead != nil {
		f.onRead()
	}
	f.mu.Lock()
	f.reads++
	f.mu.Unlock()
	return 65, 100, true
}
func (f *fakeTransport) write(code byte, v int) bool {
	if f.onWrite != nil {
		f.onWrite()
	}
	f.mu.Lock()
	f.writes = append(f.writes, [2]int{int(code), v})
	f.mu.Unlock()
	return true
}
func (f *fakeTransport) capabilities() string { return "" }
func (f *fakeTransport) close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func TestSetCoalesces(t *testing.T) {
	gate := make(chan struct{})
	f := &fakeTransport{
		onWrite: func() { <-gate },
	}
	d := &DDC{t: f, pending: map[byte]int{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go d.writer()
	// First write starts and blocks on gate; subsequent updates coalesce into one pending write.
	d.Set(VCPContrast, 10)
	time.Sleep(15 * time.Millisecond)
	for v := range 50 {
		d.Set(VCPBrightness, v)
	}
	d.Set(VCPBrightness, 80)
	close(gate)
	for range 200 {
		time.Sleep(5 * time.Millisecond)
		f.mu.Lock()
		n := len(f.writes)
		f.mu.Unlock()
		if n >= 2 {
			break
		}
	}
	d.Close()
	f.mu.Lock()
	writes := append([][2]int(nil), f.writes...)
	f.mu.Unlock()
	if len(writes) != 2 || writes[0] != [2]int{int(VCPContrast), 10} || writes[1] != [2]int{int(VCPBrightness), 80} {
		t.Errorf("writes = %v, want [contrast=10, brightness=80]", writes)
	}
}

func TestDDCSetDoesNotBlockDuringSlowRead(t *testing.T) {
	reading := make(chan struct{})
	release := make(chan struct{})
	f := &fakeTransport{
		onRead: func() {
			close(reading)
			<-release
		},
	}
	d := &DDC{t: f, pending: map[byte]int{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go d.writer()
	defer d.Close()

	doneGet := make(chan struct{})
	go func() {
		defer close(doneGet)
		d.Get(VCPBrightness)
	}()
	<-reading

	setDone := make(chan struct{})
	go func() {
		d.Set(VCPVolume, 55)
		close(setDone)
	}()
	select {
	case <-setDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("DDC.Set blocked waiting for slow Get() I2C transaction")
	}
	close(release)
	<-doneGet
}

func TestDDCClosePreventsUseAfterClose(t *testing.T) {
	f := &fakeTransport{}
	d := &DDC{t: f, pending: map[byte]int{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go d.writer()
	d.Close()

	if _, _, ok := d.Get(VCPBrightness); ok {
		t.Fatal("Get succeeded after Close")
	}
	if caps := d.Capabilities(); caps != "" {
		t.Fatalf("Capabilities returned %q after Close", caps)
	}
	if d.SetSync(VCPVolume, 20) {
		t.Fatal("SetSync succeeded after Close")
	}
	d.Set(VCPVolume, 30)
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads != 0 || len(f.writes) != 0 || !f.closed {
		t.Fatalf("transport touched after Close: reads=%d writes=%v closed=%v", f.reads, f.writes, f.closed)
	}
}

func TestDDCSetSyncWritesImmediately(t *testing.T) {
	f := &fakeTransport{}
	d := &DDC{t: f, pending: map[byte]int{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go d.writer()
	if !d.SetSync(VCPVolume, 42) {
		t.Fatal("SetSync returned false on open DDC")
	}
	d.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) != 1 || f.writes[0] != [2]int{int(VCPVolume), 42} {
		t.Fatalf("writes = %v, want [[0x62, 42]]", f.writes)
	}
}

func TestTakeInitialConsumesOnce(t *testing.T) {
	d := &DDC{
		t:       &fakeTransport{},
		initial: map[byte][2]int{VCPBrightness: {72, 100}},
		pending: map[byte]int{},
		wake:    make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	first := d.TakeInitial()
	if first[VCPBrightness] != [2]int{72, 100} {
		t.Fatalf("first TakeInitial = %v, want {72, 100}", first)
	}
	if second := d.TakeInitial(); len(second) != 0 {
		t.Fatalf("second TakeInitial = %v, want empty", second)
	}
}

func TestDDCPacketFramingAndLargeCapabilityChunk(t *testing.T) {
	// 1. Host-to-display packet framing checksum
	pkt := encodeDDCPacket([]byte{0x01, VCPBrightness})
	if len(pkt) != 4 || pkt[0] != 0x82 || pkt[1] != 0x01 || pkt[2] != VCPBrightness {
		t.Fatalf("unexpected encoded packet: %x", pkt)
	}
	wantSum := byte(0x6E ^ 0x51 ^ 0x82 ^ 0x01 ^ VCPBrightness)
	if pkt[3] != wantSum {
		t.Fatalf("packet checksum = 0x%02x, want 0x%02x", pkt[3], wantSum)
	}

	// 2. Display-to-host VCP Feature Reply framing & parsing
	rawVCP := []byte{0x6E, 0x88, 0x02, 0x00, VCPBrightness, 0x00, 0x00, 100, 0x00, 75, 0x00}
	sum := byte(0x50)
	for _, b := range rawVCP[:10] {
		sum ^= b
	}
	rawVCP[10] = sum
	buf := make([]byte, 16)
	copy(buf, rawVCP)

	payload, ok := decodeDDCReply(buf)
	if !ok {
		t.Fatal("decodeDDCReply rejected valid VCP feature reply")
	}
	val, maxVal, supported, valid := parseVCPFeatureReply(payload, VCPBrightness)
	if !valid || !supported || val != 75 || maxVal != 100 {
		t.Fatalf("parseVCPFeatureReply = (%d, %d, supported=%v, valid=%v), want (75, 100, true, true)", val, maxVal, supported, valid)
	}

	// Corrupt checksum must fail decodeDDCReply
	buf[10] ^= 0xFF
	if _, ok := decodeDDCReply(buf); ok {
		t.Fatal("decodeDDCReply accepted corrupted checksum")
	}

	// 3. Large 40-byte capability reply chunk (total 46 bytes > standard 38-byte buffer)
	chunkText := strings.Repeat("10 ", 13) + "6" // 40 ASCII bytes
	capPayload := append([]byte{0xE3, 0x00, 0x20}, []byte(chunkText)...)
	capFrame := make([]byte, 64)
	capFrame[0] = 0x6E
	capFrame[1] = 0x80 | byte(len(capPayload))
	copy(capFrame[2:], capPayload)
	capSum := byte(0x50)
	for _, b := range capFrame[:2+len(capPayload)] {
		capSum ^= b
	}
	capFrame[2+len(capPayload)] = capSum

	decCap, ok := decodeDDCReply(capFrame)
	if !ok {
		t.Fatal("decodeDDCReply rejected 40-byte capability chunk in 64-byte buffer")
	}
	offset, chunk, ok := parseCapabilitiesReply(decCap)
	if !ok || offset != 0x20 || string(chunk) != chunkText {
		t.Fatalf("parseCapabilitiesReply = (offset=0x%x, chunk=%q, ok=%v)", offset, string(chunk), ok)
	}
}

func TestVRRModesDoNotCollideWithFixed60Hz(t *testing.T) {
	vrr60 := Mode{Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 60, VRR: true}
	fixed60 := Mode{Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 60, VRR: false}
	fixed160 := Mode{Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 160, VRR: false}

	if vrr60.ID() == fixed60.ID() {
		t.Fatalf("VRR and fixed 60Hz collided on ID %q", vrr60.ID())
	}
	deduped := dedupe([]Mode{vrr60, fixed60, fixed160})
	if len(deduped) != 3 {
		t.Fatalf("dedupe dropped distinct VRR/fixed mode: got %d modes", len(deduped))
	}
	rates := RefreshRates(deduped, fixed160)
	if len(rates) != 3 || rates[0].RefreshRate != 160 || rates[1].VRR || !rates[2].VRR {
		t.Fatalf("expected [160 fixed, 60 fixed, 60 VRR], got %+v", rates)
	}
}

func TestResolutionsOrdering(t *testing.T) {
	modes := []Mode{
		{Width: 3840, Height: 2160, PixelWidth: 3840, PixelHeight: 2160, RefreshRate: 160},
		{Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 60},
		{Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 160},
		{Width: 1920, Height: 1080, PixelWidth: 3840, PixelHeight: 2160, RefreshRate: 160},
		{Width: 1024, Height: 768, PixelWidth: 1024, PixelHeight: 768, RefreshRate: 60},
	}
	current := modes[2] // 2560x1440 HiDPI @ 160Hz
	res := Resolutions(modes, current)
	if len(res) != 3 {
		t.Fatalf("expected 3 desktop resolution tiers (>=1280), got %d: %+v", len(res), res)
	}
	if !res[0].HiDPI() || res[0].Width != 2560 || res[0].RefreshRate != 160 {
		t.Fatalf("res[0] = %+v, want 2560x1440 HiDPI @ 160Hz", res[0])
	}
	if !res[1].HiDPI() || res[1].Width != 1920 {
		t.Fatalf("res[1] = %+v, want 1920x1080 HiDPI", res[1])
	}
	if res[2].HiDPI() || res[2].Width != 3840 {
		t.Fatalf("res[2] = %+v, want 3840x2160 native", res[2])
	}
}

func TestPickAVCandidatePreventsCrossDisplayHijack(t *testing.T) {
	// Single external display with 1 AV candidate always matches index 0, even
	// if IOKit ProductAttributes report byte-swapped vendor IDs or missing ProductID.
	single := Monitor{Name: "Some Monitor", Index: 0, vendor: 0x10AC, model: 0x2222, External: true}
	oddAttr := []avCandidate{{entry: 1, vendorID: 0xAC10, productID: 0, hasAttrs: true}}
	if got := pickAVCandidate(single, oddAttr, 1); got != 0 {
		t.Fatalf("single external monitor failed to open sole AV candidate: got %d, want 0", got)
	}

	// Dual external displays: Monitor 1 is HyperOS (model 0x1111, no DDC AV candidate);
	// Monitor 2 is a Dell DDC monitor (model 0x2222, byte-swapped vendor 0xAC10).
	mon1 := Monitor{Name: "REDMI 27U", Index: 0, vendor: 0x01, model: 0x1111, External: true}
	mon2 := Monitor{Name: "DELL U2723QE", Index: 1, vendor: 0x10AC, model: 0x2222, External: true}
	cands := []avCandidate{
		{entry: 1, productName: "DELL U2723QE", vendorID: 0xAC10, productID: 0x2222, hasAttrs: true},
	}
	if got := pickAVCandidate(mon1, cands, 2); got != -1 {
		t.Fatalf("mon1 hijacked mon2's AV service at index %d, want -1", got)
	}
	if got := pickAVCandidate(mon2, cands, 2); got != 0 {
		t.Fatalf("mon2 failed to match its own AV service: got %d, want 0", got)
	}
}

func TestGainsMonotonicAndNoDeadZone(t *testing.T) {
	prevR, _, _ := gains(0, 0)
	if prevR <= 0.1 || prevR >= 0.5 {
		t.Fatalf("0%% brightness gain = %v, want safe visible floor", prevR)
	}
	for pct := 1; pct <= 100; pct++ {
		r, g, b := gains(float64(pct)/100, 0)
		if !(r > prevR && r == g && r == b) {
			t.Fatalf("gain at %d%% = (%v,%v,%v) not strictly greater than %d%% (%v)", pct, r, g, b, pct-1, prevR)
		}
		prevR = r
	}
}

func TestLUTMatches(t *testing.T) {
	a := [3][]float32{{0, 0.5, 1.0}, {0, 0.4, 0.8}, {0, 0.3, 0.6}}
	b := [3][]float32{{0, 0.50002, 1.0}, {0, 0.4, 0.8}, {0, 0.3, 0.6}}
	if !lutMatches(a, b, 1e-4) {
		t.Fatal("expected post-quantization readback within 1e-4 to match")
	}
	c := [3][]float32{{0, 0.5, 1.0}, {0, 0.5, 1.0}, {0, 0.5, 1.0}}
	if lutMatches(a, c, 1e-4) {
		t.Fatal("expected external profile LUT to differ from tinted LUT")
	}
}

func TestInputNameFor(t *testing.T) {
	if got := InputNameFor("Redmi 27 NU", 0x10); got != "USB-C" {
		t.Errorf("Redmi 27 NU 0x10 = %q, want USB-C", got)
	}
	if got := InputNameFor("Redmi 27 NU", 0x11); got != "HDMI 1" {
		t.Errorf("Redmi 27 NU 0x11 = %q, want HDMI 1", got)
	}
	if got := InputNameFor(" redmi 27 nu ", 0x10); got != "USB-C" {
		t.Errorf("case/whitespace-insensitive 0x10 = %q, want USB-C", got)
	}
	if got := InputNameFor("Some Monitor", 0x10); got != "DP 2" {
		t.Errorf("other models 0x10 = %q, want DP 2", got)
	}
}
