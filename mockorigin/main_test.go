package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"testing"
	"time"

	"github.com/dotvezz/cacheProxyBench/throttle"
)

var loadOnce sync.Once

func ensureResponsesLoaded(t *testing.T) {
	t.Helper()
	var err error
	loadOnce.Do(func() {
		err = loadResponses()
	})
	if err != nil {
		t.Fatalf("loadResponses() failed: %v", err)
	}
}

func TestParseConfig(t *testing.T) {
	cfg, err := parseConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("unexpected error on defaults: %v", err)
	}
	if cfg.port != "80" || cfg.latency != 0 || cfg.speed != 0 {
		t.Fatalf("unexpected default config: %+v", cfg)
	}

	env := map[string]string{
		"PORT":    "8081",
		"LATENCY": "25ms",
		"SPEED":   "100Mbps",
	}
	cfg, err = parseConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.port != "8081" || cfg.latency != 25*time.Millisecond || cfg.speed != 12_500_000 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}

	if _, err := parseConfig(func(k string) string {
		if k == "LATENCY" {
			return "-5ms"
		}
		return ""
	}); err == nil {
		t.Errorf("expected error for negative LATENCY")
	}

	if _, err := parseConfig(func(k string) string {
		if k == "SPEED" {
			return "not-a-speed"
		}
		return ""
	}); err == nil {
		t.Errorf("expected error for invalid SPEED")
	}
}

func TestServeRequest_LatencyAndSpeed(t *testing.T) {
	ensureResponsesLoaded(t)

	const (
		latency = 40 * time.Millisecond
		// /binary_100kb is 102,400 bytes -> at 1,024,000 B/s (~8.192 Mbps), body takes ~100ms.
		speed = throttle.Speed(1_024_000)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRequest(w, r, latency, speed)
	}))
	defer srv.Close()

	// Control endpoint /_requests should not be delayed by latency.
	ctrlStart := time.Now()
	ctrlResp, err := http.Get(srv.URL + "/_requests")
	if err != nil {
		t.Fatalf("GET /_requests failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, ctrlResp.Body)
	_ = ctrlResp.Body.Close()
	if ctrlElapsed := time.Since(ctrlStart); ctrlElapsed >= latency {
		t.Errorf("/_requests took %v, expected no %v origin latency", ctrlElapsed, latency)
	}

	// Regular endpoint should incur latency before first byte and stream body at configured speed.
	var (
		start     = time.Now()
		firstByte time.Duration
	)
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/binary_100kb", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotFirstResponseByte: func() {
			firstByte = time.Since(start)
		},
	}))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /binary_100kb failed: %v", err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	totalElapsed := time.Since(start)
	if err != nil {
		t.Fatalf("reading body failed: %v", err)
	}
	if n != 102_400 {
		t.Fatalf("body size = %d, want 102400", n)
	}
	if firstByte < 30*time.Millisecond {
		t.Errorf("TTFB = %v, expected >= ~%v latency", firstByte, latency)
	}
	if totalElapsed < 120*time.Millisecond {
		t.Errorf("total elapsed = %v, expected >= ~140ms (40ms latency + 100ms body)", totalElapsed)
	}
}
