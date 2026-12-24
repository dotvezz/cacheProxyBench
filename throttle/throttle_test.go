package throttle

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
)

func TestParseSpeed(t *testing.T) {
	tests := []struct {
		input   string
		want    Speed
		wantErr bool
	}{
		{input: "", want: 0},
		{input: "0", want: 0},
		{input: "0Mbps", want: 0},
		{input: "unlimited", want: 0},
		{input: "UNLIMITED", want: 0},
		{input: "none", want: 0},
		{input: "inf", want: 0},
		{input: "1000", want: 1000},
		{input: "1_000_000", want: 1_000_000},
		{input: "8bps", want: 1},
		{input: "4bps", want: 1}, // positive speed clamps to >= 1 B/s
		{input: "500kbps", want: 62_500},
		{input: "500Kbps", want: 62_500},
		{input: "100Mbps", want: 12_500_000},
		{input: "100mbps", want: 12_500_000},
		{input: "100MBPS", want: 12_500_000},
		{input: "100Mb/s", want: 12_500_000},
		{input: "1.5Mbps", want: 187_500},
		{input: "1Gbps", want: 125_000_000},
		{input: "500KB/s", want: 500_000},
		{input: "500KiB/s", want: 512_000},
		{input: "10MB/s", want: 10_000_000},
		{input: "10MBps", want: 10_000_000},
		{input: "10MiB/s", want: 10 * 1024 * 1024},
		{input: "-10Mbps", wantErr: true},
		{input: "abc", wantErr: true},
		{input: "10foo", wantErr: true},
		{input: "10ps", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseSpeed(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseSpeed(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("ParseSpeed(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestSpeed_YAMLUnmarshal(t *testing.T) {
	rawYAML := `
speeds:
  - 100Mbps
  - "10MB/s"
  - 500KiB/s
  - unlimited
  - 0
  - 1_000_000
`
	var doc struct {
		Speeds []Speed `yaml:"speeds"`
	}
	if err := yaml.Unmarshal([]byte(rawYAML), &doc); err != nil {
		t.Fatalf("yaml.Unmarshal failed: %v", err)
	}

	want := []Speed{
		12_500_000,
		10_000_000,
		512_000,
		0,
		0,
		1_000_000,
	}
	if len(doc.Speeds) != len(want) {
		t.Fatalf("len(Speeds) = %d, want %d", len(doc.Speeds), len(want))
	}
	for i := range want {
		if doc.Speeds[i] != want[i] {
			t.Errorf("Speeds[%d] = %d, want %d", i, doc.Speeds[i], want[i])
		}
	}
}

func TestCopyDiscard_PacingAndCancel(t *testing.T) {
	// 50 KB at 500 KB/s should take ~100ms.
	payload := make([]byte, 50_000)
	speed := Speed(500_000)

	start := time.Now()
	n, err := CopyDiscard(bytes.NewReader(payload), speed, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("CopyDiscard error = %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("CopyDiscard bytes = %d, want %d", n, len(payload))
	}
	if elapsed < 80*time.Millisecond || elapsed > 250*time.Millisecond {
		t.Errorf("CopyDiscard elapsed = %v, expected ~100ms", elapsed)
	}

	// Cancellation should abort quickly even for a very slow transfer.
	cancelCh := make(chan struct{})
	go func() {
		time.Sleep(25 * time.Millisecond)
		close(cancelCh)
	}()

	start = time.Now()
	_, err = CopyDiscard(bytes.NewReader(payload), Speed(10_000), cancelCh) // would take 5s uncancelled
	elapsed = time.Since(start)
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("CopyDiscard error = %v, want ErrCanceled", err)
	}
	if elapsed > 250*time.Millisecond {
		t.Errorf("CopyDiscard cancel took %v, expected fast abort", elapsed)
	}
}

func TestWriteBytes_PacingAndFlush(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 40_000)
	speed := Speed(400_000) // ~100ms

	var buf bytes.Buffer
	flushes := 0

	start := time.Now()
	n, err := WriteBytes(context.Background(), &buf, payload, speed, func() {
		flushes++
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("WriteBytes error = %v", err)
	}
	if n != len(payload) || buf.Len() != len(payload) {
		t.Fatalf("WriteBytes wrote %d (buf %d), want %d", n, buf.Len(), len(payload))
	}
	if flushes < 2 {
		t.Errorf("expected multiple flushes during chunked streaming, got %d", flushes)
	}
	if elapsed < 80*time.Millisecond || elapsed > 250*time.Millisecond {
		t.Errorf("WriteBytes elapsed = %v, expected ~100ms", elapsed)
	}
}
