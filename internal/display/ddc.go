package display

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// MCCS VCP codes MonitorBar uses over DDC/CI.
const (
	VCPBrightness byte = 0x10
	VCPContrast   byte = 0x12
	VCPRedGain    byte = 0x16
	VCPGreenGain  byte = 0x18
	VCPBlueGain   byte = 0x1A
	VCPInput      byte = 0x60
	VCPVolume     byte = 0x62
	VCPSharpness  byte = 0x87
)

// ddcTransport is what the platform implements: blocking DDC/CI reads and
// writes, tens of milliseconds each. ddc_darwin.go speaks I2C through
// IOAVService.
type ddcTransport interface {
	read(code byte) (value, maximum int, ok bool)
	write(code byte, value int) bool
	capabilities() string
	close()
}

// DDC controls the monitor's own settings over the video cable. Get blocks;
// Set returns at once and sends only the latest value of each code, so a
// dragged slider doesn't queue up slow writes. pendingMu guards initial and
// pending (never held across I2C); busMu serializes I2C transactions and
// guards closed so Close never races an active read or write.
type DDC struct {
	t         ddcTransport
	pendingMu sync.Mutex
	busMu     sync.Mutex
	closed    bool
	initial   map[byte][2]int
	pending   map[byte]int
	wake      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// OpenDDC returns the monitor's DDC/CI channel, or an error when the
// monitor doesn't answer it: many don't, or have it off in their menu.
// Readings obtained during the liveness check are retained once for
// TakeInitial so startup probes do not duplicate I2C reads.
func (m Monitor) OpenDDC() (*DDC, error) {
	t, err := m.ddcTransport()
	if err != nil {
		return nil, err
	}
	initial := map[byte][2]int{}
	answered := false
	for _, code := range []byte{VCPBrightness, VCPInput, VCPVolume, VCPContrast} {
		if val, maxVal, ok := t.read(code); ok {
			answered = true
			if maxVal > 0 {
				initial[code] = [2]int{val, maxVal}
			}
			break
		}
	}
	if !answered {
		t.close()
		return nil, fmt.Errorf("display: no DDC/CI answer")
	}
	d := &DDC{
		t:       t,
		initial: initial,
		pending: map[byte]int{},
		wake:    make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	go d.writer()
	return d, nil
}

// TakeInitial consumes any VCP values already read during OpenDDC so the
// initial probe does not re-query the same codes on the I2C bus.
func (d *DDC) TakeInitial() map[byte][2]int {
	d.pendingMu.Lock()
	defer d.pendingMu.Unlock()
	out := d.initial
	d.initial = nil
	return out
}

// Get reads a VCP code: its value, its maximum, and whether the monitor
// supports it.
func (d *DDC) Get(code byte) (value, maximum int, ok bool) {
	d.busMu.Lock() // one transaction on the bus at a time
	defer d.busMu.Unlock()
	if d.closed {
		return 0, 0, false
	}
	return d.t.read(code)
}

// Set queues a write of a VCP code without blocking on active I2C calls.
func (d *DDC) Set(code byte, value int) {
	select {
	case <-d.done:
		return
	default:
	}
	d.pendingMu.Lock()
	if d.pending == nil {
		d.pending = map[byte]int{}
	}
	d.pending[code] = value
	d.pendingMu.Unlock()
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// SetSync writes a VCP code synchronously, dropping any stale queued value for
// the same code first. Used by one-shot headless CLI invocations before Close.
func (d *DDC) SetSync(code byte, value int) bool {
	d.pendingMu.Lock()
	delete(d.pending, code)
	d.pendingMu.Unlock()
	d.busMu.Lock()
	defer d.busMu.Unlock()
	if d.closed {
		return false
	}
	return d.t.write(code, value)
}

// Capabilities is the monitor's MCCS capability string, "" if unreadable.
func (d *DDC) Capabilities() string {
	d.busMu.Lock()
	defer d.busMu.Unlock()
	if d.closed {
		return ""
	}
	return d.t.capabilities()
}

// Close stops the writer and releases the monitor.
func (d *DDC) Close() {
	d.closeOnce.Do(func() {
		close(d.done)
		d.busMu.Lock()
		defer d.busMu.Unlock()
		d.closed = true
		d.t.close()
	})
}

func (d *DDC) writer() {
	for {
		select {
		case <-d.done:
			return
		case <-d.wake:
		}
		for {
			select {
			case <-d.done:
				return
			default:
			}
			d.pendingMu.Lock()
			var code byte
			var value int
			found := false
			for code, value = range d.pending {
				found = true
				break
			}
			if !found {
				d.pendingMu.Unlock()
				break
			}
			delete(d.pending, code)
			d.pendingMu.Unlock()

			d.busMu.Lock()
			if d.closed {
				d.busMu.Unlock()
				return
			}
			d.t.write(code, value)
			d.busMu.Unlock()
		}
	}
}

// encodeDDCPacket frames a DDC/CI host-to-display payload with its length
// byte (0x80 | len) and trailing XOR checksum (seeded with 0x6E ^ 0x51).
func encodeDDCPacket(payload []byte) []byte {
	packet := make([]byte, 0, len(payload)+2)
	packet = append(packet, 0x80|byte(len(payload)))
	packet = append(packet, payload...)
	sum := byte(0x6E ^ 0x51)
	for _, b := range packet {
		sum ^= b
	}
	return append(packet, sum)
}

// decodeDDCReply validates the source address, length marker, and XOR checksum
// (seeded with 0x50) of a raw DDC/CI reply buffer and returns the payload slice.
func decodeDDCReply(reply []byte) ([]byte, bool) {
	if len(reply) < 4 || reply[0] != 0x6E || reply[1]&0x80 == 0 {
		return nil, false
	}
	length := int(reply[1] & 0x7F)
	if length < 1 || 2+length >= len(reply) {
		return nil, false
	}
	sum := byte(0x50)
	for _, b := range reply[:2+length] {
		sum ^= b
	}
	if sum != reply[2+length] {
		return nil, false
	}
	return reply[2 : 2+length], true
}

// parseVCPFeatureReply parses an MCCS VCP Feature Reply (opcode 0x02) payload.
func parseVCPFeatureReply(payload []byte, expectedCode byte) (value, maximum int, supported, valid bool) {
	if len(payload) < 8 || payload[0] != 0x02 || payload[2] != expectedCode {
		return 0, 0, false, false
	}
	if payload[1] != 0 {
		// Reply is well-formed, and the monitor explicitly reported unsupported VCP.
		return 0, 0, false, true
	}
	maximum = int(payload[4])<<8 | int(payload[5])
	value = int(payload[6])<<8 | int(payload[7])
	return value, maximum, true, true
}

// parseCapabilitiesReply parses an MCCS Capabilities Reply (opcode 0xE3) payload.
func parseCapabilitiesReply(payload []byte) (offset int, chunk []byte, ok bool) {
	if len(payload) < 3 || payload[0] != 0xE3 {
		return 0, nil, false
	}
	offset = int(payload[1])<<8 | int(payload[2])
	return offset, payload[3:], true
}

type avCandidate struct {
	entry        uint32
	productName  string
	vendorID     uint32
	productID    uint32
	serialNumber uint32
	hasAttrs     bool
}

func sameEDIDUint16(a, b uint32) bool {
	if a == 0 || b == 0 {
		return false
	}
	if a == b {
		return true
	}
	// CoreGraphics and IOKit ProductAttributes can report EDID 16-bit IDs in
	// opposite byte orders (e.g. 0x10AC vs 0xAC10).
	if a <= 0xFFFF && b <= 0xFFFF {
		swapped := ((a & 0xFF) << 8) | ((a >> 8) & 0xFF)
		return swapped == b
	}
	return false
}

// pickAVCandidate selects the IOAVService candidate matching Monitor m.
// When only one external display is connected and one external AV service
// exists, it always selects that service regardless of adapter EDID quirks;
// on multi-monitor setups, it matches ProductID/VendorID/Name and refuses to
// hijack another connected display's service.
func pickAVCandidate(m Monitor, candidates []avCandidate, externalDisplayCount int) int {
	if len(candidates) == 0 {
		return -1
	}
	if externalDisplayCount <= 1 && len(candidates) == 1 {
		return 0
	}

	bestIdx := -1
	bestScore := 0
	for i, c := range candidates {
		score := 0
		if m.model != 0 && c.hasAttrs && c.productID != 0 {
			if !sameEDIDUint16(c.productID, m.model) {
				// Explicitly belongs to a different monitor model on a multi-display setup.
				continue
			}
			score += 4
			if sameEDIDUint16(c.vendorID, m.vendor) {
				score += 2
			}
			if m.serial != 0 && c.serialNumber == m.serial {
				score += 4
			}
		}
		if m.Name != "" && c.productName != "" && strings.EqualFold(strings.TrimSpace(m.Name), strings.TrimSpace(c.productName)) {
			score += 3
		}
		if i == m.Index {
			score += 1
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return bestIdx
	}
	if m.Index >= 0 && m.Index < len(candidates) && candidates[m.Index].productID == 0 {
		return m.Index
	}
	return -1
}

var inputOverrides = map[string]map[int]string{
	"Redmi 27 NU": {0x10: "USB-C"},
}

// InputNameFor names an input using the monitor model's MCCS deviations.
func InputNameFor(model string, code int) string {
	for name, overrides := range inputOverrides {
		if strings.EqualFold(strings.TrimSpace(model), name) {
			if n, ok := overrides[code]; ok {
				return n
			}
		}
	}
	return InputName(code)
}

// InputName names an MCCS input source code.
func InputName(code int) string {
	names := map[int]string{0x01: "VGA", 0x03: "DVI", 0x04: "DVI 2", 0x0F: "DP", 0x10: "DP 2",
		0x11: "HDMI 1", 0x12: "HDMI 2", 0x13: "HDMI 3", 0x19: "USB-C", 0x1B: "USB-C", 0x1C: "USB-C 2"}
	if n, ok := names[code]; ok {
		return n
	}
	return fmt.Sprintf("Input %02X", code)
}

// ParseCapabilities reads the vcp(...) section of an MCCS capability
// string, e.g. "vcp(10 12 60(0F 11 12))", into each code and its values.
func ParseCapabilities(caps string) map[byte][]int {
	start := strings.Index(strings.ToLower(caps), "vcp(")
	if start < 0 {
		return nil
	}
	out := map[byte][]int{}
	depth, token := 1, ""
	var current byte
	haveCurrent := false
	flush := func() {
		for i := 0; i+2 <= len(token); i += 2 {
			b, err := strconv.ParseUint(token[i:i+2], 16, 8)
			if err != nil {
				continue
			}
			if depth == 1 {
				current, haveCurrent = byte(b), true
				out[current] = out[current][:0:0]
			} else if haveCurrent {
				out[current] = append(out[current], int(b))
			}
		}
		token = ""
	}
	for _, r := range caps[start+4:] {
		switch r {
		case '(':
			flush()
			depth++
		case ')':
			flush()
			if depth--; depth == 0 {
				return out
			}
		case ' ':
			flush()
		default:
			token += string(r)
		}
	}
	return out
}
