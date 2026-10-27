package mitv

import (
	"context"
	"errors"
	"net"
	"slices"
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
	name, err := l.DeviceNameContext(ctx)
	if err != nil {
		return false
	}
	if namedMonitor(name) {
		return true
	}
	sources, err := l.SourcesContext(ctx)
	return err == nil && hasMonitorInput(sources)
}

func namedMonitor(name string) bool {
	return strings.Contains(name, "显示器") || strings.Contains(strings.ToLower(name), "monitor")
}

func hasMonitorInput(sources []Source) bool {
	return slices.ContainsFunc(sources, func(s Source) bool { return s.ID == SourceDP || s.ID == SourceUSBC })
}

func Discover() (string, error) {
	var (
		mu      sync.Mutex
		display string
		wg      sync.WaitGroup
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Throttle concurrent dials to prevent socket exhaustion while scanning /24 promptly.
	sem := make(chan struct{}, 64)

	dialer := net.Dialer{Timeout: 500 * time.Millisecond}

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

			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(target, "6095"))
			if err != nil {
				return
			}
			conn.Close()

			if !New(target).IsMonitorContext(ctx) {
				return
			}

			mu.Lock()
			defer mu.Unlock()
			display = target
			cancel() // Early exit when a monitor is found
		}(host)
	}
	wg.Wait()
	if display != "" {
		return display, nil
	}
	return "", ErrNotFound
}

// candidates lists the other addresses of each private IPv4 /24 we are on.
func candidates() []string {
	var hosts []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil || ip.IsLoopback() || !ip.IsPrivate() {
			continue
		}
		for last := 1; last < 255; last++ {
			if byte(last) != ip[3] {
				hosts = append(hosts, net.IPv4(ip[0], ip[1], ip[2], byte(last)).String())
			}
		}
	}
	return hosts
}
