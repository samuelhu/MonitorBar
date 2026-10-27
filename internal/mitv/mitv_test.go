package mitv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
