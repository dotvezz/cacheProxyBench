package benchmark

import (
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const maxSupportedCPU = 1024

var cpusFlag = flag.String("cpus", "", "CPU list for tester affinity (overrides x-tester-cpuset in compose.yml; use 'all' to disable)")

// applyConfiguredTesterAffinity pins all OS threads of the benchmark process to the CPU list
// configured via -cpus or x-tester-cpuset in compose.yml.
func applyConfiguredTesterAffinity() {
	raw := strings.TrimSpace(*cpusFlag)
	if raw == "" {
		if spec, ok := findAndLoadComposeSpec(); ok {
			raw = strings.TrimSpace(spec.TesterCPUSet)
		}
	}

	switch strings.ToLower(raw) {
	case "", "all", "none":
		return
	}

	cpus, err := parseCPUSetList(raw)
	if err != nil || len(cpus) == 0 {
		return
	}
	_, _ = applyProcessCPUAffinity(cpus)
}

// parseCPUSetList parses a Linux cpuset specification like "0-3,8-11" into a sorted,
// deduplicated slice of logical CPU IDs.
func parseCPUSetList(raw string) ([]int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}

	seen := make(map[int]bool)
	var out []int

	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("invalid cpuset %q: empty segment", raw)
		}

		if loStr, hiStr, isRange := strings.Cut(part, "-"); isRange {
			lo, err1 := strconv.Atoi(strings.TrimSpace(loStr))
			hi, err2 := strconv.Atoi(strings.TrimSpace(hiStr))
			if err1 != nil || err2 != nil || lo < 0 || hi < lo || hi >= maxSupportedCPU {
				return nil, fmt.Errorf("invalid cpuset range %q in %q", part, raw)
			}
			for cpu := lo; cpu <= hi; cpu++ {
				if !seen[cpu] {
					seen[cpu] = true
					out = append(out, cpu)
				}
			}
			continue
		}

		cpu, err := strconv.Atoi(part)
		if err != nil || cpu < 0 || cpu >= maxSupportedCPU {
			return nil, fmt.Errorf("invalid cpu %q in %q", part, raw)
		}
		if !seen[cpu] {
			seen[cpu] = true
			out = append(out, cpu)
		}
	}

	slices.Sort(out)
	return out, nil
}

func intersectSortedCPUs(wanted, allowed []int) []int {
	if len(allowed) == 0 {
		return slices.Clone(wanted)
	}
	allowedSet := make(map[int]bool, len(allowed))
	for _, c := range allowed {
		allowedSet[c] = true
	}
	var out []int
	for _, c := range wanted {
		if allowedSet[c] {
			out = append(out, c)
		}
	}
	return out
}
