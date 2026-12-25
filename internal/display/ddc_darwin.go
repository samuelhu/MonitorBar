//go:build darwin

package display

import (
	"bytes"
	"errors"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

// Apple Silicon reaches the display's I2C bus through these IOKit calls,
// which Apple doesn't document; DDC/CI talks to address 0x37 on it.
var (
	ioavServiceCreateWithService func(alloc uintptr, service uint32) uintptr
	ioavServiceReadI2C           func(service uintptr, chip, offset uint32, buf *byte, size uint32) int32
	ioavServiceWriteI2C          func(service uintptr, chip, offset uint32, buf *byte, size uint32) int32
	ioavOnce                     sync.Once
	ioavErr                      error
)

func loadIOAV() error {
	ioavOnce.Do(func() {
		load()
		io, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			ioavErr = err
			return
		}
		for fn, name := range map[any]string{
			&ioavServiceCreateWithService: "IOAVServiceCreateWithService",
			&ioavServiceReadI2C:           "IOAVServiceReadI2C",
			&ioavServiceWriteI2C:          "IOAVServiceWriteI2C",
		} {
			if _, err := purego.Dlsym(io, name); err != nil { // Intel Macs lack them
				ioavErr = err
				return
			}
			purego.RegisterLibFunc(fn, io, name)
		}
	})
	return ioavErr
}

type ioavDDC struct{ service uintptr }

func activeExternalDisplayCount() int {
	var ids [16]uint32
	var n uint32
	cgGetActiveDisplayList(uint32(len(ids)), &ids[0], &n)
	ext := 0
	for _, d := range ids[:n] {
		if cgDisplayIsBuiltin(d) == 0 {
			ext++
		}
	}
	return ext
}

// ddcTransport opens the external IOAVService matching m. On single-monitor
// setups it always opens the sole external DCPAVServiceProxy; on multi-monitor
// setups it matches DisplayAttributes so MonitorBar never drives the wrong
// monitor's backlight or volume.
func (m Monitor) ddcTransport() (ddcTransport, error) {
	if err := loadIOAV(); err != nil {
		return nil, err
	}
	if m.handle != 0 && !m.External && cgDisplayIsBuiltin(m.handle) != 0 {
		return nil, errors.New("display: built-in display does not support DDC/CI")
	}

	var iter uint32
	if ioServiceGetMatchingServices(0, ioServiceMatching("DCPAVServiceProxy"), &iter) != 0 {
		return nil, errors.New("display: no AV services")
	}
	defer ioObjectRelease(iter)

	locKey := cfStringCreateWithCString(0, "Location", utf8Encoding)
	defer cfRelease(locKey)
	attrsKey := cfStringCreateWithCString(0, "DisplayAttributes", utf8Encoding)
	defer cfRelease(attrsKey)
	prodAttrsKey := cfStringCreateWithCString(0, "ProductAttributes", utf8Encoding)
	defer cfRelease(prodAttrsKey)
	prodNameKey := cfStringCreateWithCString(0, "ProductName", utf8Encoding)
	defer cfRelease(prodNameKey)
	mfgKey := cfStringCreateWithCString(0, "LegacyManufacturerID", utf8Encoding)
	defer cfRelease(mfgKey)
	prodIDKey := cfStringCreateWithCString(0, "ProductID", utf8Encoding)
	defer cfRelease(prodIDKey)
	serialKey := cfStringCreateWithCString(0, "SerialNumber", utf8Encoding)
	defer cfRelease(serialKey)

	plane := append([]byte("IOService"), 0)

	var candidates []avCandidate
	defer func() {
		for _, c := range candidates {
			if c.entry != 0 {
				ioObjectRelease(c.entry)
			}
		}
	}()

	for entry := ioIteratorNext(iter); entry != 0; entry = ioIteratorNext(iter) {
		location := ioRegistryEntryCreateCFProperty(entry, locKey, 0, 0)
		external := goCFString(location) == "External"
		if location != 0 {
			cfRelease(location)
		}
		if !external {
			ioObjectRelease(entry)
			continue
		}
		cand := avCandidate{entry: entry}
		if attrs := ioRegistryEntrySearchCFProperty(entry, &plane[0], attrsKey, 0, ioRegistrySearchParents); attrs != 0 {
			if cfGetTypeID(attrs) == cfDictionaryGetTypeID() {
				if prod := cfDictionaryGetValue(attrs, prodAttrsKey); prod != 0 && cfGetTypeID(prod) == cfDictionaryGetTypeID() {
					cand.productName = goCFString(cfDictionaryGetValue(prod, prodNameKey))
					if v, ok := goCFInt(cfDictionaryGetValue(prod, mfgKey)); ok {
						cand.vendorID = uint32(v)
						cand.hasAttrs = true
					}
					if v, ok := goCFInt(cfDictionaryGetValue(prod, prodIDKey)); ok {
						cand.productID = uint32(v)
						cand.hasAttrs = true
					}
					if v, ok := goCFInt(cfDictionaryGetValue(prod, serialKey)); ok {
						cand.serialNumber = uint32(v)
					}
				}
			}
			cfRelease(attrs)
		}
		candidates = append(candidates, cand)
	}

	if len(candidates) == 0 {
		return nil, errors.New("display: no external AV service")
	}

	chosen := pickAVCandidate(m, candidates, activeExternalDisplayCount())
	if chosen < 0 {
		return nil, errors.New("display: no matching AV service for display")
	}
	service := ioavServiceCreateWithService(0, candidates[chosen].entry)
	if service == 0 {
		return nil, errors.New("display: unable to open IOAVService")
	}
	return &ioavDDC{service: service}, nil
}

func (d *ioavDDC) read(code byte) (value, maximum int, ok bool) {
	for range 3 {
		// Use exact 11-byte MCCS VCP Feature Reply buffer so IOAVServiceReadI2C
		// never clocks past the slave's 11-byte FIFO and triggers an I2C NACK.
		reply := make([]byte, 11)
		if d.send([]byte{0x01, code}) && d.receive(reply) {
			if payload, validFrame := decodeDDCReply(reply); validFrame {
				val, maxVal, supported, validVCP := parseVCPFeatureReply(payload, code)
				if validVCP {
					return val, maxVal, supported
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0, 0, false
}

func (d *ioavDDC) write(code byte, value int) bool {
	return d.send([]byte{0x03, code, byte(value >> 8), byte(value)})
}

func (d *ioavDDC) capabilities() string {
	var caps []byte
	for len(caps) < 4096 {
		// Standard 38-byte MCCS Capabilities Reply frame (32-byte payload chunk)
		// avoids clocking past slave FIFO on strict I2C controllers.
		reply := make([]byte, 38)
		offset := len(caps)
		if !d.send([]byte{0xF3, byte(offset >> 8), byte(offset)}) || !d.receive(reply) {
			break
		}
		payload, ok := decodeDDCReply(reply)
		if !ok {
			break
		}
		repOffset, chunk, ok := parseCapabilitiesReply(payload)
		if !ok || len(chunk) == 0 || (offset > 0 && repOffset != offset) {
			break
		}
		caps = append(caps, chunk...)
		if bytes.IndexByte(chunk, 0) >= 0 {
			break
		}
	}
	if i := bytes.IndexByte(caps, 0); i >= 0 {
		caps = caps[:i]
	}
	return string(caps)
}

func (d *ioavDDC) close() {
	if d.service != 0 {
		cfRelease(d.service)
		d.service = 0
	}
}

// send writes a DDC/CI packet: length, payload, checksum. It goes out twice,
// as some monitors hardware-ACK the first frame while waking their MCU and
// drop the payload (especially noticeable on write-only VCPVolume/VCPBrightness).
func (d *ioavDDC) send(payload []byte) bool {
	packet := encodeDDCPacket(payload)
	sent := false
	for range 2 {
		time.Sleep(10 * time.Millisecond)
		if ioavServiceWriteI2C(d.service, 0x37, 0x51, &packet[0], uint32(len(packet))) == 0 {
			sent = true
		}
	}
	return sent
}

// receive reads a reply buffer after the 50ms DDC/CI turnaround window.
func (d *ioavDDC) receive(reply []byte) bool {
	time.Sleep(50 * time.Millisecond)
	return ioavServiceReadI2C(d.service, 0x37, 0x51, &reply[0], uint32(len(reply))) == 0
}
