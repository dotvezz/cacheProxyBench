package benchmark

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dotvezz/cacheProxyBench/profiles"
	"github.com/dotvezz/cacheProxyBench/throttle"
)

func TestRun(t *testing.T) {
	type args struct {
		p profiles.Profile
	}
	tests := []struct {
		name         string
		args         args
		wantTimeline []Result
		wantErr      bool
	}{
		{
			name: "simple two requests",
			args: args{
				p: profiles.Profile{
					Name: "just two requests",
					Tracks: []profiles.Track{
						{
							Name: "two requests",
							From: 0,
							To:   time.Second,
							RPS:  2,
							Paths: []string{
								"/small_css",
							},
						},
					},
				},
			},
		},
		{
			name: "375_000 small requests at 75_000 requests per second",
			args: args{
				p: profiles.Profile{
					Tracks: []profiles.Track{
						{
							From: 0,
							To:   time.Second * 5,
							RPS:  75_000,
							Paths: []string{
								"/small_css",
							},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			timeline := NewTimeline(tt.args.p.PlannedRequestCount())
			Run(tt.args.p, timeline).Wait()

			fmt.Println(timeline.Len())
			fmt.Println(timeline.Misses())
			fmt.Println(timeline.Hits())
		})
	}
}

func TestRun_ClientSpeeds(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 60_000) // 60 KB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Status", "test; hit")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	prevHost := *host
	*host = srv.URL
	defer func() {
		*host = prevHost
	}()

	// 4 requests over 1s (RPS=4) cycling between:
	// - unlimited (0) -> fast (< 30ms)
	// - 500 KB/s      -> ~120ms for 60 KB
	p := profiles.Profile{
		Name: "mixed client speeds",
		Tracks: []profiles.Track{
			{
				Name: "fast and slow clients",
				From: 0,
				To:   time.Second,
				RPS:  4,
				Paths: []string{
					"/asset",
				},
				Speeds: []throttle.Speed{
					0,
					500_000,
				},
			},
		},
	}

	timeline := NewTimeline(p.PlannedRequestCount())
	Run(p, timeline).Wait()

	results := timeline.Results()
	if len(results) != 4 {
		t.Fatalf("len(results) = %d, want 4", len(results))
	}
	if timeline.Errors() != 0 {
		t.Fatalf("unexpected errors: %d (first=%v)", timeline.Errors(), results[0].Error)
	}
	if timeline.Hits() != 4 {
		t.Errorf("Hits() = %d, want 4", timeline.Hits())
	}

	var fastCount, slowCount int
	for _, r := range results {
		dur := r.Completed - r.Sent
		if dur < 50*time.Millisecond {
			fastCount++
		} else if dur >= 90*time.Millisecond {
			slowCount++
		}
	}
	if fastCount != 2 || slowCount != 2 {
		t.Errorf("expected 2 fast and 2 slow completions, got fast=%d slow=%d (results=%+v)", fastCount, slowCount, results)
	}
}
