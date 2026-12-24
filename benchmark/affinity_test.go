package benchmark

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestParseCPUSetList(t *testing.T) {
	tests := []struct {
		input   string
		want    []int
		wantErr bool
	}{
		{input: "", want: nil},
		{input: "0", want: []int{0}},
		{input: "0-3,8-11", want: []int{0, 1, 2, 3, 8, 9, 10, 11}},
		{input: " 8, 2-4, 3 ", want: []int{2, 3, 4, 8}},
		{input: "5-2", wantErr: true},
		{input: "-1", wantErr: true},
		{input: "0,,2", wantErr: true},
		{input: "abc", wantErr: true},
		{input: "2048", wantErr: true},
	}

	for _, tt := range tests {
		got, err := parseCPUSetList(tt.input)
		if (err != nil) != tt.wantErr {
			t.Fatalf("parseCPUSetList(%q) err = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && !slices.Equal(got, tt.want) {
			t.Errorf("parseCPUSetList(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestComposeSpec_TesterCPUSet(t *testing.T) {
	spec, err := parseComposeFile(filepath.Join("..", "compose.yml"))
	if err != nil {
		t.Fatalf("parseComposeFile(../compose.yml) failed: %v", err)
	}
	if spec.TesterCPUSet != "0-3,8-11" {
		t.Fatalf("spec.TesterCPUSet = %q, want %q", spec.TesterCPUSet, "0-3,8-11")
	}
	cpus, err := parseCPUSetList(spec.TesterCPUSet)
	if err != nil {
		t.Fatalf("parseCPUSetList(%q) failed: %v", spec.TesterCPUSet, err)
	}
	want := []int{0, 1, 2, 3, 8, 9, 10, 11}
	if !slices.Equal(cpus, want) {
		t.Errorf("parsed x-tester-cpuset = %v, want %v", cpus, want)
	}
}
