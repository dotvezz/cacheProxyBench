package throttle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	minChunkSize = 512
	maxChunkSize = 32 * 1024
	minSleep     = time.Millisecond
)

// ErrCanceled is returned when a throttled transfer is aborted via its cancel channel.
var ErrCanceled = errors.New("throttled transfer canceled")

var chunkBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, maxChunkSize)
		return &buf
	},
}

// Speed represents a data transfer rate in bytes per second.
// A zero or negative Speed indicates an unlimited (unthrottled) rate.
type Speed int64

// ParseSpeed parses a human-readable transfer speed string into bytes per second.
//
// Supported examples:
//   - "0", "", "unlimited", "none", "inf" -> 0 (unlimited)
//   - "100Mbps", "100mbps", "500kbps", "1Gbps", "100Mb/s" -> bits per second (SI decimal, /8)
//   - "10MB/s", "10MBps", "500KB/s", "100B/s" -> bytes per second (SI decimal)
//   - "10MiB/s", "500KiB/s", "1GiB/s" -> bytes per second (IEC binary)
//   - "1048576", "1_000_000" -> raw bytes per second
func ParseSpeed(raw string) (Speed, error) {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}

	switch strings.ToLower(s) {
	case "", "0", "unlimited", "none", "inf":
		return 0, nil
	}

	numEnd := 0
	for numEnd < len(s) {
		c := s[numEnd]
		if (c >= '0' && c <= '9') || c == '.' || c == '_' {
			numEnd++
			continue
		}
		if (c == '+' || c == '-') && numEnd == 0 {
			numEnd++
			continue
		}
		if (c == 'e' || c == 'E') && numEnd > 0 && numEnd+1 < len(s) {
			next := s[numEnd+1]
			if (next >= '0' && next <= '9') || ((next == '+' || next == '-') && numEnd+2 < len(s) && s[numEnd+2] >= '0' && s[numEnd+2] <= '9') {
				numEnd += 2
				continue
			}
		}
		break
	}

	if numEnd == 0 {
		return 0, fmt.Errorf("invalid speed %q: missing numeric value", raw)
	}

	numStr := strings.ReplaceAll(s[:numEnd], "_", "")
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, fmt.Errorf("invalid speed %q: invalid number", raw)
	}
	if val < 0 {
		return 0, fmt.Errorf("invalid speed %q: speed cannot be negative", raw)
	}

	unit := strings.TrimSpace(s[numEnd:])
	if unit == "" {
		if val == 0 {
			return 0, nil
		}
		if val > float64(math.MaxInt64) {
			return 0, fmt.Errorf("invalid speed %q: value overflows int64", raw)
		}
		res := int64(math.Round(val))
		if res < 1 {
			res = 1
		}
		return Speed(res), nil
	}

	lowerUnit := strings.ToLower(unit)
	dataUnit := unit
	hadPS := false
	switch {
	case strings.HasSuffix(lowerUnit, "/sec"):
		dataUnit = unit[:len(unit)-4]
	case strings.HasSuffix(lowerUnit, "/s"):
		dataUnit = unit[:len(unit)-2]
	case strings.HasSuffix(lowerUnit, "ps"):
		dataUnit = unit[:len(unit)-2]
		hadPS = true
	}

	if len(dataUnit) == 0 {
		return 0, fmt.Errorf("invalid speed %q: unrecognized unit %q", raw, unit)
	}

	lastChar := dataUnit[len(dataUnit)-1]
	if lastChar != 'b' && lastChar != 'B' {
		return 0, fmt.Errorf("invalid speed %q: unrecognized unit %q", raw, unit)
	}

	// Lowercase 'b' denotes bits (e.g. Mbps, kbps, Mb/s). All-uppercase *BPS (e.g. 100MBPS)
	// also denotes bits per second, whereas uppercase 'B' in MB/s or MBps denotes bytes.
	isBits := lastChar == 'b' || (hadPS && unit == strings.ToUpper(unit))

	prefix := strings.ToLower(dataUnit[:len(dataUnit)-1])
	var scale float64
	switch prefix {
	case "":
		scale = 1
	case "k":
		scale = 1e3
	case "m":
		scale = 1e6
	case "g":
		scale = 1e9
	case "t":
		scale = 1e12
	case "ki":
		scale = 1024
	case "mi":
		scale = 1024 * 1024
	case "gi":
		scale = 1024 * 1024 * 1024
	case "ti":
		scale = 1024 * 1024 * 1024 * 1024
	default:
		return 0, fmt.Errorf("invalid speed %q: unrecognized unit prefix %q", raw, prefix)
	}

	if val == 0 {
		return 0, nil
	}

	bps := val * scale
	if isBits {
		bps /= 8.0
	}
	if bps > float64(math.MaxInt64) {
		return 0, fmt.Errorf("invalid speed %q: value overflows int64", raw)
	}

	res := int64(math.Round(bps))
	if res < 1 {
		res = 1
	}
	return Speed(res), nil
}

// BytesPerSecond returns the rate in bytes per second, or 0 if unlimited.
func (s Speed) BytesPerSecond() int64 {
	if s <= 0 {
		return 0
	}
	return int64(s)
}

// Unlimited reports whether the speed has no rate limit.
func (s Speed) Unlimited() bool {
	return s <= 0
}

// DurationForBytes returns the expected wall-clock duration required to transfer n bytes at speed s.
func (s Speed) DurationForBytes(n int64) time.Duration {
	if s <= 0 || n <= 0 {
		return 0
	}
	return time.Duration(float64(n) * float64(time.Second) / float64(s))
}

// ChunkSize returns a streaming chunk size (~10ms of data, clamped between 512B and 32KiB).
func (s Speed) ChunkSize() int {
	if s <= 0 {
		return maxChunkSize
	}
	cs := int(s / 100)
	if cs < minChunkSize {
		return minChunkSize
	}
	if cs > maxChunkSize {
		return maxChunkSize
	}
	return cs
}

// String formats Speed in a human-readable form.
func (s Speed) String() string {
	if s <= 0 {
		return "unlimited"
	}
	bits := int64(s) * 8
	switch {
	case bits%1_000_000_000 == 0:
		return fmt.Sprintf("%dGbps", bits/1_000_000_000)
	case bits%1_000_000 == 0:
		return fmt.Sprintf("%dMbps", bits/1_000_000)
	case bits%1_000 == 0:
		return fmt.Sprintf("%dkbps", bits/1_000)
	default:
		return fmt.Sprintf("%dB/s", int64(s))
	}
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Speed) UnmarshalText(text []byte) error {
	parsed, err := ParseSpeed(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// UnmarshalYAML implements goccy/go-yaml's BytesUnmarshaler so both strings and integers decode cleanly.
func (s *Speed) UnmarshalYAML(b []byte) error {
	parsed, err := ParseSpeed(string(b))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (s Speed) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// CopyDiscard reads r until EOF, discarding the bytes while pacing reads to at most speed.
// If speed <= 0, it delegates directly to io.Copy(io.Discard, r) with no throttling overhead.
func CopyDiscard(r io.Reader, speed Speed, cancelCh <-chan struct{}) (int64, error) {
	if speed <= 0 {
		return io.Copy(io.Discard, r)
	}

	bufPtr := chunkBufPool.Get().(*[]byte)
	defer chunkBufPool.Put(bufPtr)
	buf := (*bufPtr)[:speed.ChunkSize()]

	start := time.Now()
	var (
		total int64
		timer *time.Timer
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		if cancelCh != nil {
			select {
			case <-cancelCh:
				return total, ErrCanceled
			default:
			}
		}

		n, err := r.Read(buf)
		if n > 0 {
			total += int64(n)
			wait := speed.DurationForBytes(total) - time.Since(start)
			if wait >= minSleep {
				if timer == nil {
					timer = time.NewTimer(wait)
				} else {
					timer.Reset(wait)
				}
				select {
				case <-timer.C:
				case <-cancelCh:
					return total, ErrCanceled
				}
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
	}
}

// WriteBytes writes data to w paced at speed, calling flush (if non-nil) after each chunk.
// If speed <= 0 or the transfer takes less than 1ms, data is written in a single call.
func WriteBytes(ctx context.Context, w io.Writer, data []byte, speed Speed, flush func()) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if speed <= 0 || speed.DurationForBytes(int64(len(data))) < minSleep {
		return w.Write(data)
	}

	if flush != nil {
		flush()
	}

	chunkSize := speed.ChunkSize()
	start := time.Now()
	written := 0

	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for written < len(data) {
		end := written + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[written:end]

		wait := speed.DurationForBytes(int64(end)) - time.Since(start)
		if wait >= minSleep {
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			select {
			case <-timer.C:
			case <-ctx.Done():
				return written, ctx.Err()
			}
		} else {
			select {
			case <-ctx.Done():
				return written, ctx.Err()
			default:
			}
		}

		n, err := w.Write(chunk)
		written += n
		if err != nil {
			return written, err
		}
		if flush != nil {
			flush()
		}
	}

	return written, nil
}
