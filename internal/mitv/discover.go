package mitv

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNotFound means no HyperOS monitor answered on the local network.
var ErrNotFound = errors.New("mitv: no monitor found")

// IsMonitor tells a monitor from other devices with the same remote API. A
// renamed monitor is identified by its DP or USB-C input instead of its name.
func (l *Link) IsMonitor() bool {
	return l.IsMonitorContext(context.Background())
}

func (l *Link) IsMonitorContext(ctx context.Context) bool {
	_, ok := l.probeMonitorSources(ctx)
	return ok
}

// probeMonitorSources verifies that l is a HyperOS monitor and returns its
// input list when already fetched (or fetches it once for named monitors).
func (l *Link) probeMonitorSources(ctx context.Context) ([]Source, bool) {
	name, err := l.DeviceNameContext(ctx)
	if err != nil {
		return nil, false
	}
	if namedMonitor(name) {
		// Named monitor confirmed; callers such as DiscoverMonitorContext can
		// optionally fetch sources next without failing IsMonitor if sources are empty.
		return nil, true
	}
	sources, err := l.SourcesContext(ctx)
	if err != nil || !hasMonitorInput(sources) {
		return nil, false
	}
	return sources, true
}

func namedMonitor(name string) bool {
	return strings.Contains(name, "显示器") || strings.Contains(strings.ToLower(name), "monitor")
}

func hasMonitorInput(sources []Source) bool {
	return slices.ContainsFunc(sources, func(s Source) bool { return s.ID == SourceDP || s.ID == SourceUSBC })
}

// DiscoverMonitorContext scans active physical LAN subnets for a HyperOS
// monitor with caller cancellation, returning both its host IP and non-empty
// input sources so callers do not repeat getsources unnecessarily.
func DiscoverMonitorContext(parent context.Context) (string, []Source, error) {
	var (
		mu           sync.Mutex
		foundHost    string
		foundSources []Source
		wg           sync.WaitGroup
	)
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()

	// Throttle concurrent dials to prevent socket exhaustion while scanning promptly.
	sem := make(chan struct{}, 64)
	dialer := net.Dialer{Timeout: 500 * time.Millisecond}
	portStr := strconv.Itoa(Port)

	for _, host := range candidates() {
		if ctx.Err() != nil {
			break
		}

		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(target, portStr))
			if err != nil {
				return
			}
			conn.Close()

			link := New(target)
			sources, ok := link.probeMonitorSources(ctx)
			if !ok {
				return
			}
			if len(sources) == 0 {
				sources, _ = link.SourcesContext(ctx)
			}

			mu.Lock()
			if foundHost == "" {
				foundHost = target
				foundSources = sources
				cancel() // Early exit once the first valid monitor answers
			}
			mu.Unlock()
		}(host)
	}
	wg.Wait()
	if foundHost != "" {
		return foundHost, foundSources, nil
	}
	return "", nil, ErrNotFound
}

type ifaceNet struct {
	name  string
	flags net.Flags
	ipnet *net.IPNet
}

// candidates lists peer IPv4 addresses on active physical LAN interfaces,
// honoring subnet masks (such as /23 or /22, capped at /22 = 1022 hosts) and
// prioritizing the local /24 block first.
func candidates() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return fallbackCandidates()
	}
	var nets []ifaceNet
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok {
				nets = append(nets, ifaceNet{name: iface.Name, flags: iface.Flags, ipnet: ipnet})
			}
		}
	}
	return subnetCandidates(nets)
}

func fallbackCandidates() []string {
	addrs, _ := net.InterfaceAddrs()
	var nets []ifaceNet
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok {
			nets = append(nets, ifaceNet{name: "en0", flags: net.FlagUp | net.FlagBroadcast, ipnet: ipnet})
		}
	}
	return subnetCandidates(nets)
}

func isVirtualOrTunnelInterface(name string, flags net.Flags) bool {
	if flags&net.FlagUp == 0 || flags&net.FlagLoopback != 0 || flags&net.FlagPointToPoint != 0 {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{
		"lo", "utun", "ipsec", "ppp", "tun", "tap", "gif", "stf",
		"awdl", "llw", "bridge", "vmenet", "vmnet", "vboxnet", "docker", "tailscale",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// subnetCandidates expands private IPv4 subnets up to /22 while placing peers
// in the host's own /24 ahead of adjacent blocks so /24 setups finish first
// and /23 or /22 Wi-Fi networks still discover the display.
func subnetCandidates(nets []ifaceNet) []string {
	var primary, adjacent []string
	seen := map[uint32]bool{}

	for _, n := range nets {
		if isVirtualOrTunnelInterface(n.name, n.flags) || n.ipnet == nil {
			continue
		}
		ip4 := n.ipnet.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || !ip4.IsPrivate() {
			continue
		}
		ones, bits := n.ipnet.Mask.Size()
		if bits != 32 || ones <= 0 || ones > 30 {
			ones = 24
		}
		effectiveOnes := max(ones, 22) // cap scan breadth at /22 (up to 1022 hosts per NIC)
		mask := uint32(0xFFFFFFFF) << (32 - effectiveOnes)
		self := binary.BigEndian.Uint32(ip4)
		seen[self] = true

		// Also mark true subnet network & broadcast addresses unusable when un-capped.
		origMask := uint32(0xFFFFFFFF) << (32 - ones)
		origNet := self & origMask
		origBcast := origNet | ^origMask

		base := self & mask
		limit := base | ^mask
		selfSlash24 := self & 0xFFFFFF00

		for cur := base; cur <= limit; cur++ {
			if cur == origNet || cur == origBcast || seen[cur] {
				continue
			}
			// Skip .0 and .255 only on /24-or-smaller subnets; on /23 or /22,
			// intermediate .0 and .255 addresses are valid host IPs, though
			// consumer routers rarely assign .0, keeping them in adjacent is safe.
			if ones >= 24 && (cur&0xFF == 0 || cur&0xFF == 255) {
				continue
			}
			seen[cur] = true
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], cur)
			s := net.IPv4(b[0], b[1], b[2], b[3]).String()
			if cur&0xFFFFFF00 == selfSlash24 {
				primary = append(primary, s)
			} else {
				adjacent = append(adjacent, s)
			}
		}
	}
	return append(primary, adjacent...)
}
