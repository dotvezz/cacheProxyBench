//go:build linux

package benchmark

import (
	"os"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

const bitsPerWord = 8 * int(unsafe.Sizeof(uintptr(0)))

type linuxCPUMask [maxSupportedCPU / bitsPerWord]uintptr

func getThreadAffinity(tid int) ([]int, error) {
	var mask linuxCPUMask
	_, _, errno := syscall.RawSyscall(
		syscall.SYS_SCHED_GETAFFINITY,
		uintptr(tid),
		unsafe.Sizeof(mask),
		uintptr(unsafe.Pointer(&mask[0])),
	)
	if errno != 0 {
		return nil, errno
	}

	var cpus []int
	for wordIdx, word := range mask {
		if word == 0 {
			continue
		}
		for bit := 0; bit < bitsPerWord; bit++ {
			if (word & (uintptr(1) << bit)) != 0 {
				cpus = append(cpus, wordIdx*bitsPerWord+bit)
			}
		}
	}
	return cpus, nil
}

func setThreadAffinity(tid int, cpus []int) error {
	var mask linuxCPUMask
	for _, cpu := range cpus {
		if cpu < 0 || cpu >= maxSupportedCPU {
			continue
		}
		mask[cpu/bitsPerWord] |= uintptr(1) << (cpu % bitsPerWord)
	}

	_, _, errno := syscall.RawSyscall(
		syscall.SYS_SCHED_SETAFFINITY,
		uintptr(tid),
		unsafe.Sizeof(mask),
		uintptr(unsafe.Pointer(&mask[0])),
	)
	if errno != 0 {
		return errno
	}
	return nil
}

// applyProcessCPUAffinity restricts all existing OS threads in /proc/self/task (and therefore
// all future cloned runtime threads) to wanted, intersected with the currently allowed CPU mask.
func applyProcessCPUAffinity(wanted []int) ([]int, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	allowed, err := getThreadAffinity(0)
	effective := wanted
	if err == nil && len(allowed) > 0 {
		effective = intersectSortedCPUs(wanted, allowed)
		// Respect an external disjoint taskset mask rather than failing with EINVAL.
		if len(effective) == 0 {
			return allowed, nil
		}
	}

	if err := setThreadAffinity(0, effective); err != nil {
		return nil, err
	}

	// Pin all already-spawned Go runtime threads (sysmon, GC workers, etc.).
	// Two passes ensure any thread cloned mid-pass inherits or receives the mask.
	for range 2 {
		entries, err := os.ReadDir("/proc/self/task")
		if err != nil {
			break
		}
		for _, entry := range entries {
			if tid, err := strconv.Atoi(entry.Name()); err == nil && tid > 0 {
				_ = setThreadAffinity(tid, effective)
			}
		}
	}

	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(len(effective))
	}

	return effective, nil
}
