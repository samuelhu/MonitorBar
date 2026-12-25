package mitv

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestVolumeRejectsInvalidRangeAndClamps(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	link := New("127.0.0.1")
	link.client = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req.URL.Host = u.Host
			return http.DefaultTransport.RoundTrip(req)
		}),
	}

	// Finding #1: maxVolume=0 with volume=50 must return an error, never 5000.
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"zero maxVolume", `{"msg":"success","data":{"volume":50,"maxVolume":0}}`},
		{"missing maxVolume", `{"msg":"success","data":{"volume":50}}`},
		{"negative maxVolume", `{"msg":"success","data":{"volume":10,"maxVolume":-5}}`},
		{"negative volume", `{"msg":"success","data":{"volume":-1,"maxVolume":100}}`},
		{"excessive maxVolume", `{"msg":"success","data":{"volume":10,"maxVolume":5000}}`},
	} {
		body = tc.payload
		if v, err := link.Volume(); err == nil {
			t.Errorf("%s: expected error, got volume %d", tc.name, v)
		}
		if raw, maxV, err := link.VolumeRaw(); err == nil {
			t.Errorf("%s: expected VolumeRaw error, got %d/%d", tc.name, raw, maxV)
		}
	}

	// Out-of-ceiling volume > maxVolume is clamped to maxVolume (100%).
	body = `{"msg":"success","data":{"volume":99,"maxVolume":15}}`
	raw, maxV, err := link.VolumeRaw()
	if err != nil || raw != 15 || maxV != 15 {
		t.Fatalf("expected clamped 15/15, got %d/%d (err=%v)", raw, maxV, err)
	}
	pct, err := link.Volume()
	if err != nil || pct != 100 {
		t.Fatalf("expected 100%%, got %d%% (err=%v)", pct, err)
	}

	// Normal 15-step device: 6/15 -> 40%.
	body = `{"msg":"success","data":{"volume":6,"maxVolume":15}}`
	raw, maxV, err = link.VolumeRaw()
	if err != nil || raw != 6 || maxV != 15 {
		t.Fatalf("expected 6/15, got %d/%d (err=%v)", raw, maxV, err)
	}
	pct, err = link.Volume()
	if err != nil || pct != 40 {
		t.Fatalf("expected 40%%, got %d%% (err=%v)", pct, err)
	}
}

func TestHostValidationRejectsPortAndPathInjection(t *testing.T) {
	for _, bad := range []string{
		"",
		"   ",
		"192.168.1.10:8080",
		"::1",
		"[::1]",
		"192.168.1.10/path",
		"192.168.1.10?x=1",
		"user@192.168.1.10",
		"192.168.1.10#frag",
	} {
		l := New(bad)
		if l.Host != "" {
			t.Errorf("New(%q).Host = %q, want empty", bad, l.Host)
		}
		if _, err := l.DeviceName(); err == nil {
			t.Errorf("New(%q).DeviceName() succeeded, want error", bad)
		}
		// Direct struct mutation must also be rejected by callContext.
		raw := &Link{Host: bad, client: sharedClient}
		if _, err := raw.DeviceName(); err == nil {
			t.Errorf("Link{Host: %q}.DeviceName() succeeded, want error", bad)
		}
	}
}

func TestSharedClientPreservesProxyAndBypassesLAN(t *testing.T) {
	tr, ok := sharedClient.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("expected sharedClient.Transport to have a Proxy function")
	}
	for _, rawURL := range []string{
		"http://192.168.1.25:6095/request",
		"http://10.0.0.5:6095/request",
		"http://127.0.0.1:6095/request",
		"http://169.254.10.20:6095/request",
		"http://mi-monitor.local:6095/request",
		"http://mimonitor:6095/request",
	} {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		p, err := tr.Proxy(req)
		if err != nil || p != nil {
			t.Errorf("Proxy(%q) = %v, %v; want nil (direct LAN)", rawURL, p, err)
		}
	}
}

func TestIsMonitor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		deviceName string
		sources    string
		want       bool
	}{
		{"named monitor", "Xiaomi Monitor", `[]`, true},
		{"renamed monitor with DP", "厉害的REDMI G Pro 27U", `[{"sourceId":23,"sourceName":"HDMI1"},{"sourceId":29,"sourceName":"DVI"}]`, true},
		{"renamed monitor with USB-C", "My display", `[{"sourceId":30,"sourceName":"USB-C"}]`, true},
		{"HDMI-only TV", "小米电视", `[{"sourceId":23,"sourceName":"HDMI1"},{"sourceId":24,"sourceName":"HDMI2"}]`, false},
		{"unnamed device without inputs", "", `[]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("action") {
				case "isalive":
					fmt.Fprintf(w, `{"msg":"success","data":{"devicename":%q}}`, tc.deviceName)
				case "getsources":
					fmt.Fprintf(w, `{"msg":"success","data":{"sourceList":%s}}`, tc.sources)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			if got := link.IsMonitor(); got != tc.want {
				t.Errorf("IsMonitor() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSourcesCorrectsDPName(t *testing.T) {
	link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"msg":"success","data":{"sourceList":[{"sourceId":29,"sourceName":"DVI"},{"sourceId":23,"sourceName":"HDMI1"}]}}`)
	}))
	defer srv.Close()
	sources, err := link.Sources()
	if err != nil {
		t.Fatal(err)
	}
	if sources[0].Name != "DP" || sources[1].Name != "HDMI1" {
		t.Errorf("Sources() names = %q, %q; want DP, HDMI1", sources[0].Name, sources[1].Name)
	}
}

func TestIsMonitorContextCancellation(t *testing.T) {
	started := make(chan struct{})
	link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- link.IsMonitorContext(ctx) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor probe did not start")
	}
	cancel()
	select {
	case got := <-done:
		if got {
			t.Error("cancelled monitor probe succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("monitor probe did not stop after cancellation")
	}
}

func TestSubnetCandidatesSlash23Slash16CapAndVirtualFilter(t *testing.T) {
	mustCIDR := func(s string) *net.IPNet {
		ip, ipnet, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		ipnet.IP = ip
		return ipnet
	}

	virtuals := []ifaceNet{
		{name: "utun3", flags: net.FlagUp | net.FlagPointToPoint, ipnet: mustCIDR("10.8.0.2/24")},
		{name: "bridge100", flags: net.FlagUp | net.FlagBroadcast, ipnet: mustCIDR("192.168.64.1/24")},
		{name: "awdl0", flags: net.FlagUp | net.FlagBroadcast, ipnet: mustCIDR("192.168.99.2/24")},
		{name: "en1", flags: net.FlagBroadcast, ipnet: mustCIDR("192.168.2.5/24")},
	}
	if got := subnetCandidates(virtuals); len(got) != 0 {
		t.Fatalf("expected virtual/down interfaces to yield 0 candidates, got %d", len(got))
	}

	slash23 := []ifaceNet{
		{name: "en0", flags: net.FlagUp | net.FlagBroadcast, ipnet: mustCIDR("192.168.1.50/23")},
	}
	got23 := subnetCandidates(slash23)
	if len(got23) == 0 {
		t.Fatal("expected /23 candidates")
	}
	if slices.Contains(got23, "192.168.1.50") {
		t.Fatal("self IP should not be in candidates")
	}
	idxLocal := slices.Index(got23, "192.168.1.20")
	idxAdj := slices.Index(got23, "192.168.0.120")
	if idxLocal < 0 || idxAdj < 0 {
		t.Fatalf("missing local (%d) or adjacent /23 peer (%d)", idxLocal, idxAdj)
	}
	if idxLocal > idxAdj {
		t.Fatalf("expected local /24 peer (idx %d) before adjacent /23 peer (idx %d)", idxLocal, idxAdj)
	}

	slash16 := []ifaceNet{
		{name: "en0", flags: net.FlagUp | net.FlagBroadcast, ipnet: mustCIDR("10.20.3.15/16")},
	}
	got16 := subnetCandidates(slash16)
	if len(got16) > 1024 || len(got16) < 500 {
		t.Fatalf("/16 candidate count = %d, want capped /22 (~1023 hosts)", len(got16))
	}
}

func TestContextMethodsCancelCleanly(t *testing.T) {
	link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := link.SelectContext(ctx, 29); err == nil {
		t.Error("SelectContext with cancelled ctx succeeded")
	}
	if _, _, err := link.VolumeRawContext(ctx); err == nil {
		t.Error("VolumeRawContext with cancelled ctx succeeded")
	}
	if err := link.PressContext(ctx, "volumeup"); err == nil {
		t.Error("PressContext with cancelled ctx succeeded")
	}
}

func TestCallContextReusesKeepAliveAndRejectsNon200(t *testing.T) {
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	var conns atomic.Int32

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(statusCode.Load()))
		// Trailing newline must be drained so http.Transport reuses the socket.
		fmt.Fprint(w, "{\"msg\":\"success\",\"data\":{}}\n")
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	link := New("127.0.0.1")
	link.client = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req.URL.Host = u.Host
			return http.DefaultTransport.RoundTrip(req)
		}),
	}
	for range 5 {
		if err := link.Press("volumeup"); err != nil {
			t.Fatalf("Press failed: %v", err)
		}
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("expected 1 reused HTTP/1.1 connection across 5 requests, got %d", got)
	}

	statusCode.Store(http.StatusInternalServerError)
	if err := link.Press("volumeup"); err == nil {
		t.Fatal("expected HTTP 500 to return an error")
	}
}

func TestStepVolumeConvergesAfterOSDWakeSwallow(t *testing.T) {
	var vol atomic.Int32
	vol.Store(2) // out of 15
	var swallowed atomic.Bool

	link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("action") {
		case "getvolume":
			fmt.Fprintf(w, `{"msg":"success","data":{"volume":%d,"maxVolume":15}}`, vol.Load())
		case "keyevent":
			if !swallowed.Swap(true) {
				// First keyevent only wakes the OSD without changing volume.
				fmt.Fprint(w, `{"msg":"success","data":{}}`)
				return
			}
			switch r.URL.Query().Get("keycode") {
			case "volumeup":
				if vol.Load() < 15 {
					vol.Add(1)
				}
			case "volumedown":
				if vol.Load() > 0 {
					vol.Add(-1)
				}
			}
			fmt.Fprint(w, `{"msg":"success","data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	actual, maxVol, verified, err := link.StepVolumeContext(
		context.Background(),
		2, 15, true,
		func() int { return 40 }, // 40% of 15 == step 6
		StepVolumeOptions{StepDelay: 0, SettleDelay: 0, MaxRetries: 2},
	)
	if err != nil {
		t.Fatalf("StepVolumeContext error: %v", err)
	}
	if !verified || maxVol != 15 || actual != 6 || vol.Load() != 6 {
		t.Fatalf("expected converged verified step 6/15, got actual=%d/%d hw=%d verified=%v", actual, maxVol, vol.Load(), verified)
	}
}

func TestStepVolumeAbortsOnLockedAudioNoProgress(t *testing.T) {
	var presses atomic.Int32
	link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("action") {
		case "getvolume":
			fmt.Fprint(w, `{"msg":"success","data":{"volume":0,"maxVolume":15}}`)
		case "keyevent":
			presses.Add(1)
			fmt.Fprint(w, `{"msg":"success","data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	actual, _, verified, err := link.StepVolumeContext(
		context.Background(),
		0, 15, true,
		func() int { return 20 }, // 3 steps
		StepVolumeOptions{StepDelay: 0, SettleDelay: 0, MaxRetries: 3},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !verified || actual != 0 {
		t.Fatalf("expected verified stuck at 0, got actual=%d verified=%v", actual, verified)
	}
	// Initial pass (3 presses) + 1 retry with zero progress (3 presses) -> abort immediately.
	if got := presses.Load(); got != 6 {
		t.Fatalf("expected bounded 6 presses on locked audio, got %d", got)
	}
}

func TestStepVolumeTracksDynamicTargetReversal(t *testing.T) {
	var vol atomic.Int32
	vol.Store(5)
	var target atomic.Int32
	target.Store(60) // step 9
	var reversed atomic.Bool

	link, srv := newTestLink(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("action") {
		case "getvolume":
			fmt.Fprintf(w, `{"msg":"success","data":{"volume":%d,"maxVolume":15}}`, vol.Load())
		case "keyevent":
			if r.URL.Query().Get("keycode") == "volumeup" {
				vol.Add(1)
				if vol.Load() == 7 && !reversed.Swap(true) {
					target.Store(20) // reverse direction to step 3 mid-chase
				}
			} else if r.URL.Query().Get("keycode") == "volumedown" {
				vol.Add(-1)
			}
			fmt.Fprint(w, `{"msg":"success","data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	actual, maxVol, verified, err := link.StepVolumeContext(
		context.Background(),
		5, 15, true,
		func() int { return int(target.Load()) },
		StepVolumeOptions{StepDelay: 0, SettleDelay: 0, MaxRetries: 2},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !verified || maxVol != 15 || actual != 3 || vol.Load() != 3 {
		t.Fatalf("expected reversal to converge at 3/15, got actual=%d/%d hw=%d verified=%v", actual, maxVol, vol.Load(), verified)
	}
}

func newTestLink(t *testing.T, handler http.Handler) (*Link, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	u, err := url.Parse(srv.URL)
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	link := New("127.0.0.1")
	link.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req.URL.Host = u.Host
		return http.DefaultTransport.RoundTrip(req)
	})}
	return link, srv
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
