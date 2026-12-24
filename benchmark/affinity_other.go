//go:build !linux

package benchmark

func applyProcessCPUAffinity(wanted []int) ([]int, error) {
	return nil, nil
}
