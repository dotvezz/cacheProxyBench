package benchmark

import (
	"slices"
	"sync"
	"time"
)

func NewTimeline(length int) *Timeline {
	t := Timeline{}
	t.results = make([]Result, length)
	t.mutex = &sync.Mutex{}
	return &t
}

type Timeline struct {
	results   []Result
	cursor    int
	mutex     *sync.Mutex
	resultsMu sync.Mutex

	resourceMu      sync.RWMutex
	startTime       time.Time
	targetContainer string
	resources       []ResourceSample
}

func (t *Timeline) lockResults() {
	t.resultsMu.Lock()
	if t.mutex != nil {
		t.mutex.Lock()
	}
}

func (t *Timeline) unlockResults() {
	if t.mutex != nil {
		t.mutex.Unlock()
	}
	t.resultsMu.Unlock()
}

func (t *Timeline) Len() int {
	if t == nil {
		return 0
	}
	t.lockResults()
	defer t.unlockResults()
	return t.cursor
}

func (t *Timeline) Append(result Result) {
	t.lockResults()
	defer t.unlockResults()
	if len(t.results) <= t.cursor {
		t.results = append(t.results, result)
	} else {
		t.results[t.cursor] = result
	}
	t.cursor++
}

func (t *Timeline) Results() []Result {
	if t == nil {
		return nil
	}
	t.lockResults()
	defer t.unlockResults()
	return slices.Clone(t.results[:t.cursor])
}

// CopyResults copies all recorded results into dst (growing it if needed) and returns the populated slice.
// This allows callers like the live TUI to snapshot results without per-frame heap allocations.
func (t *Timeline) CopyResults(dst []Result) []Result {
	if t == nil {
		return dst[:0]
	}
	t.lockResults()
	defer t.unlockResults()
	n := t.cursor
	if cap(dst) < n {
		dst = make([]Result, n)
	} else {
		dst = dst[:n]
	}
	copy(dst, t.results[:n])
	return dst
}

func (t *Timeline) SetStartTime(start time.Time) {
	if t == nil {
		return
	}
	t.resourceMu.Lock()
	defer t.resourceMu.Unlock()
	t.startTime = start
}

func (t *Timeline) StartTime() time.Time {
	if t == nil {
		return time.Time{}
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	return t.startTime
}

func (t *Timeline) count(pred func(Result) bool) int {
	if t == nil {
		return 0
	}
	n := 0
	for _, r := range t.Results() {
		if pred(r) {
			n++
		}
	}
	return n
}

// Hits returns the number of cache-hit results in the timeline.
func (t *Timeline) Hits() int {
	return t.count(func(r Result) bool { return r.Hit })
}

// Misses returns the number of cache-hit results in the timeline.
func (t *Timeline) Misses() int {
	return t.count(func(r Result) bool { return !r.Hit })
}

// Collapsed returns the number of collapsed results in the timeline.
func (t *Timeline) Collapsed() int {
	return t.count(func(r Result) bool { return r.Collapsed })
}

// Errors returns the number of results with a non-nil error in the timeline.
func (t *Timeline) Errors() int {
	return t.count(func(r Result) bool { return r.Error != nil })
}

func (t *Timeline) avgDuration(extract func(Result) time.Duration) time.Duration {
	if t == nil {
		return 0
	}
	results := t.Results()
	if len(results) == 0 {
		return 0
	}
	var sum time.Duration
	for _, r := range results {
		sum += extract(r)
	}
	return sum / time.Duration(len(results))
}

// AvgFirstByte returns the average time to first byte across all results.
func (t *Timeline) AvgFirstByte() time.Duration {
	return t.avgDuration(func(r Result) time.Duration {
		return r.FirstByte - r.Sent
	})
}

// AvgCompleted returns the average completion duration across all results.
func (t *Timeline) AvgCompleted() time.Duration {
	return t.avgDuration(func(r Result) time.Duration { return r.Completed - r.Sent })
}

type Result struct {
	Sent      time.Duration
	FirstByte time.Duration
	Completed time.Duration
	Hit       bool
	Collapsed bool
	Error     error
}

// ResourceSample represents a point-in-time CPU and memory utilization reading
// for the target proxy container, aligned to the benchmark's startTime clock.
type ResourceSample struct {
	At          time.Duration
	CPUPercent  float64 // 100.0 = 1 full CPU core
	MemoryBytes uint64  // Working-set memory (memory.current - inactive_file)
	TotalBytes  uint64  // Raw cgroup memory.current
	AnonBytes   uint64  // Process anonymous memory (heap/stack)
	ShmBytes    uint64  // Shared memory and tmpfs
	FileBytes   uint64  // Page cache (including shmem)
}

func (t *Timeline) SetTargetContainer(service string) {
	if t == nil {
		return
	}
	t.resourceMu.Lock()
	defer t.resourceMu.Unlock()
	t.targetContainer = service
}

func (t *Timeline) TargetContainer() string {
	if t == nil {
		return ""
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	return t.targetContainer
}

func (t *Timeline) AppendResourceSample(sample ResourceSample) {
	if t == nil {
		return
	}
	t.resourceMu.Lock()
	defer t.resourceMu.Unlock()
	t.resources = append(t.resources, sample)
}

func (t *Timeline) ResourceSamples() []ResourceSample {
	if t == nil {
		return nil
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	if len(t.resources) == 0 {
		return nil
	}
	return slices.Clone(t.resources)
}

func (t *Timeline) HasResourceMetrics() bool {
	if t == nil {
		return false
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	return len(t.resources) > 0
}

func (t *Timeline) AvgCPU() float64 {
	if t == nil {
		return 0
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	if len(t.resources) == 0 {
		return 0
	}
	var sum float64
	for _, s := range t.resources {
		sum += s.CPUPercent
	}
	return sum / float64(len(t.resources))
}

func (t *Timeline) PeakCPU() float64 {
	if t == nil {
		return 0
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	var peak float64
	for _, s := range t.resources {
		if s.CPUPercent > peak {
			peak = s.CPUPercent
		}
	}
	return peak
}

func (t *Timeline) AvgMemory() uint64 {
	if t == nil {
		return 0
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	if len(t.resources) == 0 {
		return 0
	}
	var sum uint64
	for _, s := range t.resources {
		sum += s.MemoryBytes
	}
	return sum / uint64(len(t.resources))
}

func (t *Timeline) PeakMemory() uint64 {
	if t == nil {
		return 0
	}
	t.resourceMu.RLock()
	defer t.resourceMu.RUnlock()
	var peak uint64
	for _, s := range t.resources {
		if s.MemoryBytes > peak {
			peak = s.MemoryBytes
		}
	}
	return peak
}
