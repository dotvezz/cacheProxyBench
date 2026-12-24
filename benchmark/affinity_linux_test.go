//go:build linux

package benchmark

import (
	"os"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

func TestApplyProcessCPUAffinity_Linux(t *testing.T) {
	origCPUs, err := getThreadAffinity(0)
	if err != nil || len(origCPUs) == 0 {
		t.Skipf("sched_getaffinity unavailable: %v", err)
	}
	origProcs := runtime.GOMAXPROCS(0)

	t.Cleanup(func() {
		_, _ = applyProcessCPUAffinity(origCPUs)
		runtime.GOMAXPROCS(origProcs)
	})

	target := []int{origCPUs[0]}
	if len(origCPUs) >= 2 {
		target = []int{origCPUs[0], origCPUs[len(origCPUs)-1]}
	}

	effective, err := applyProcessCPUAffinity(target)
	if err != nil {
		t.Fatalf("applyProcessCPUAffinity(%v) error: %v", target, err)
	}
	if !slices.Equal(effective, target) {
		t.Fatalf("effective CPUs = %v, want %v", effective, target)
	}
	if os.Getenv("GOMAXPROCS") == "" && runtime.GOMAXPROCS(0) != len(target) {
		t.Errorf("GOMAXPROCS = %d, want %d", runtime.GOMAXPROCS(0), len(target))
	}

	entries, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Fatalf("ReadDir(/proc/self/task): %v", err)
	}
	for _, entry := range entries {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil || tid <= 0 {
			continue
		}
		got, err := getThreadAffinity(tid)
		if err != nil {
			continue // thread exited between ReadDir and getThreadAffinity
		}
		if !slices.Equal(got, target) {
			t.Errorf("thread %d affinity = %v, want %v", tid, got, target)
		}
	}
}
