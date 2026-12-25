// Package mitv talks to the LAN remote API of Xiaomi HyperOS displays and
// TVs: the HTTP server on port 6095 that switches inputs and changes volume.
package mitv

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Port is where the remote API listens.
const Port = 6095

// maxResponseSize caps HTTP response bodies to prevent OOM from untrusted network endpoints.
const maxResponseSize = 64 * 1024

// ErrRejected means the device answered but refused the request.
var ErrRejected = errors.New("mitv: request rejected")

// Source is an input of the display, such as HDMI1 (23) or DP (29).
type Source struct {
	ID   int
	Name string
}

const (
	SourceDP   = 29
	SourceUSBC = 30
)

var sourceNames = map[int]string{SourceDP: "DP"}

// lanSafeProxy bypasses environment HTTP proxies for direct LAN/loopback IPs,
// mDNS .local names, and single-label local hostnames, while honoring
// http.ProxyFromEnvironment for any routed domain.
func lanSafeProxy(req *http.Request) (*url.URL, error) {
	host := req.URL.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			return nil, nil
		}
	}
	lower := strings.ToLower(host)
	if strings.HasSuffix(lower, ".local") || (lower != "" && !strings.Contains(lower, ".")) {
		return nil, nil
	}
	return http.ProxyFromEnvironment(req)
}

// sharedClient pools persistent TCP connections across LAN calls and discovery probes.
var sharedClient = &http.Client{
	Timeout: 4 * time.Second,
	Transport: &http.Transport{
		Proxy: lanSafeProxy,
		DialContext: (&net.Dialer{
			Timeout:   2 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     15 * time.Second,
		DisableCompression:  true,
	},
}

// Link is a client for one device.
type Link struct {
	Host   string
	client *http.Client
}

func cleanHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" || strings.ContainsAny(host, " :/?#@[]\\\r\n\t") {
		return ""
	}
	return host
}

func New(host string) *Link {
	return &Link{Host: cleanHost(host), client: sharedClient}
}

// DeviceName answers whether the device is reachable, with its name.
func (l *Link) DeviceName() (string, error) {
	return l.DeviceNameContext(context.Background())
}

// DeviceNameContext answers whether the device is reachable, with context cancellation support.
func (l *Link) DeviceNameContext(ctx context.Context) (string, error) {
	var data struct {
		DeviceName string `json:"devicename"`
	}
	err := l.callContext(ctx, "request", url.Values{"action": {"isalive"}}, &data)
	return data.DeviceName, err
}

func (l *Link) Sources() ([]Source, error) {
	return l.SourcesContext(context.Background())
}

func (l *Link) SourcesContext(ctx context.Context) ([]Source, error) {
	var data struct {
		SourceList []struct {
			SourceID   int    `json:"sourceId"`
			SourceName string `json:"sourceName"`
		} `json:"sourceList"`
	}
	if err := l.callContext(ctx, "controller", url.Values{"action": {"getsources"}}, &data); err != nil {
		return nil, err
	}
	sources := make([]Source, len(data.SourceList))
	for i, s := range data.SourceList {
		sources[i] = Source{ID: s.SourceID, Name: cmp.Or(sourceNames[s.SourceID], s.SourceName)}
	}
	return sources, nil
}

// Select switches input. changesource2 takes the numeric id, so it also
// reaches DP and USB-C, which the name-based changesource rejects.
func (l *Link) Select(sourceID int) error {
	return l.SelectContext(context.Background(), sourceID)
}

// SelectContext switches input with context cancellation support.
func (l *Link) SelectContext(ctx context.Context, sourceID int) error {
	return l.callContext(ctx, "controller", url.Values{"action": {"changesource2"}, "sourceid": {strconv.Itoa(sourceID)}}, nil)
}

// VolumeRaw reads the device's raw volume step and maximum volume step.
func (l *Link) VolumeRaw() (volume, maxVolume int, err error) {
	return l.VolumeRawContext(context.Background())
}

// VolumeRawContext reads raw volume steps with context cancellation support.
func (l *Link) VolumeRawContext(ctx context.Context) (volume, maxVolume int, err error) {
	var data struct {
		Volume    int `json:"volume"`
		MaxVolume int `json:"maxVolume"`
	}
	if err := l.callContext(ctx, "controller", url.Values{"action": {"getvolume"}}, &data); err != nil {
		return 0, 0, err
	}
	if data.MaxVolume <= 0 || data.MaxVolume > 1000 || data.Volume < 0 {
		return 0, 0, errors.New("mitv: invalid volume range")
	}
	vol := min(data.Volume, data.MaxVolume)
	return vol, data.MaxVolume, nil
}

// Volume reads the volume on a 0...100 scale, rounded to the nearest integer.
func (l *Link) Volume() (int, error) {
	return l.VolumeContext(context.Background())
}

// PercentToStep converts a 0..100 percentage into a hardware volume step in 0..maxVol.
func PercentToStep(percent, maxVol int) int {
	if maxVol <= 0 {
		return 0
	}
	pct := max(0, min(percent, 100))
	return max(0, min((pct*maxVol+50)/100, maxVol))
}

// StepToPercent converts a hardware volume step in 0..maxVol into a 0..100 percentage.
func StepToPercent(step, maxVol int) int {
	if maxVol <= 0 {
		return 0
	}
	s := max(0, min(step, maxVol))
	return max(0, min((s*100+maxVol/2)/maxVol, 100))
}

const (
	// DefaultVolumeStepDelay paces consecutive ±1 remote key events so HyperOS
	// monitors do not drop rapid bursts.
	DefaultVolumeStepDelay = 40 * time.Millisecond
	// DefaultVolumeSettleDelay waits for the monitor's audio daemon to commit
	// the final step before verifying via getvolume.
	DefaultVolumeSettleDelay = 80 * time.Millisecond
)

// StepVolumeOptions configures pacing and corrective verification for StepVolumeContext.
type StepVolumeOptions struct {
	StepDelay   time.Duration // default DefaultVolumeStepDelay when < 0; 0 allowed for tests
	SettleDelay time.Duration // default DefaultVolumeSettleDelay when < 0; 0 allowed for tests
	MaxRetries  int           // corrective verification passes after OSD wake/drop; default 2 when <= 0
}

func waitTimer(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// StepVolumeContext drives the device's volume toward targetPct() using ±1 key
// events with pacing, settle delay, and closed-loop getvolume verification so
// OSD wake-up swallows or dropped rapid presses are corrected automatically.
func (l *Link) StepVolumeContext(
	ctx context.Context,
	startRaw, startMax int,
	synced bool,
	targetPct func() int,
	opts StepVolumeOptions,
) (actual, maxVol int, verified bool, err error) {
	stepDelay := opts.StepDelay
	if stepDelay < 0 {
		stepDelay = DefaultVolumeStepDelay
	}
	settleDelay := opts.SettleDelay
	if settleDelay < 0 {
		settleDelay = DefaultVolumeSettleDelay
	}
	maxRetries := opts.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 2
	}

	actual, maxVol = startRaw, startMax
	if !synced || maxVol <= 0 {
		syncCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		raw, mv, syncErr := l.VolumeRawContext(syncCtx)
		cancel()
		if syncErr != nil {
			return actual, maxVol, false, syncErr
		}
		actual, maxVol = raw, mv
		verified = true
	}
	actual = max(0, min(actual, maxVol))

	maxTotalSteps := maxVol*3 + 10
	totalSteps := 0
	corrections := 0
	prevTarget := -1
	prevDist := -1

	for {
		sentThisPass := 0
		for target := PercentToStep(targetPct(), maxVol); target != actual; target = PercentToStep(targetPct(), maxVol) {
			if ctx.Err() != nil {
				return actual, maxVol, verified, ctx.Err()
			}
			if totalSteps >= maxTotalSteps {
				break
			}
			key, delta := "volumeup", 1
			if target < actual {
				key, delta = "volumedown", -1
			}
			stepCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			pressErr := l.PressContext(stepCtx, key)
			cancel()
			if pressErr != nil {
				return actual, maxVol, verified, pressErr
			}
			actual += delta
			sentThisPass++
			totalSteps++
			verified = false
			if PercentToStep(targetPct(), maxVol) != actual && stepDelay > 0 {
				if !waitTimer(ctx, stepDelay) {
					return actual, maxVol, verified, ctx.Err()
				}
			}
		}

		if sentThisPass == 0 {
			break
		}
		if settleDelay > 0 {
			if !waitTimer(ctx, settleDelay) {
				return actual, maxVol, verified, ctx.Err()
			}
		}
		// User moved the target during settle: chase immediately without wasting a readback.
		if PercentToStep(targetPct(), maxVol) != actual {
			corrections = 0
			prevTarget = -1
			prevDist = -1
			continue
		}

		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		raw, mv, readErr := l.VolumeRawContext(readCtx)
		cancel()
		if readErr != nil {
			// Presses succeeded; keep estimated position instead of spinning or reporting failure.
			return actual, maxVol, false, nil
		}
		actual, maxVol = raw, mv
		verified = true

		newTarget := PercentToStep(targetPct(), maxVol)
		if actual == newTarget {
			break
		}
		if prevTarget != -1 && newTarget != prevTarget {
			corrections = 0
			prevTarget = newTarget
			prevDist = -1
			continue
		}
		dist := actual - newTarget
		if dist < 0 {
			dist = -dist
		}
		if prevTarget == newTarget && prevDist >= 0 && dist >= prevDist {
			// Hardware is not moving (e.g. locked audio output): stop instead of spamming keys.
			break
		}
		prevTarget = newTarget
		prevDist = dist
		corrections++
		if corrections > maxRetries {
			break
		}
	}
	return actual, maxVol, verified, nil
}

// VolumeContext reads the percentage volume with context cancellation support.
func (l *Link) VolumeContext(ctx context.Context) (int, error) {
	vol, maxVol, err := l.VolumeRawContext(ctx)
	if err != nil {
		return 0, err
	}
	return StepToPercent(vol, maxVol), nil
}

// Press sends a remote key such as "volumeup", "volumedown", "home" or "back".
func (l *Link) Press(key string) error {
	return l.PressContext(context.Background(), key)
}

// PressContext sends a remote key with context cancellation support.
func (l *Link) PressContext(ctx context.Context, key string) error {
	return l.callContext(ctx, "controller", url.Values{"action": {"keyevent"}, "keycode": {key}}, nil)
}

func (l *Link) callContext(ctx context.Context, path string, query url.Values, data any) error {
	host := cleanHost(l.Host)
	if host == "" {
		return errors.New("mitv: invalid host")
	}
	u := url.URL{
		Scheme:   "http",
		Host:     net.JoinHostPort(host, strconv.Itoa(Port)),
		Path:     "/" + path,
		RawQuery: query.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseSize))
		return fmt.Errorf("mitv: unexpected HTTP status %d", resp.StatusCode)
	}

	// Drain the full bounded body so trailing whitespace/newlines never prevent
	// HTTP/1.1 keep-alive connection reuse in http.Transport.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return err
	}
	if len(body) > maxResponseSize {
		return errors.New("mitv: response too large")
	}

	var envelope struct {
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return err
	}
	if envelope.Msg != "success" {
		return ErrRejected
	}
	if data == nil || len(envelope.Data) == 0 {
		return nil
	}
	return json.Unmarshal(envelope.Data, data)
}
