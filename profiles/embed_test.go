package profiles

import (
	"testing"
)

func TestGetIncluded(t *testing.T) {
	included := GetIncluded()

	if len(included) < 2 {
		t.Fatalf("GetIncluded() len = %d, want at least 2", len(included))
	}

	defaultProfile, err := GetTarget("default")
	if err != nil {
		t.Fatalf("GetTarget(\"default\") error = %v", err)
	}
	if defaultProfile.Name != "Default Benchmark" {
		t.Errorf("default profile Name = %q, want %q", defaultProfile.Name, "Default Benchmark")
	}

	hasSpeeds := false
	for _, tr := range defaultProfile.Tracks {
		if len(tr.Speeds) > 0 {
			hasSpeeds = true
			break
		}
	}
	if !hasSpeeds {
		t.Errorf("expected default profile to include tracks with configured client speeds")
	}

	simpleProfile, err := GetTarget("simple")
	if err != nil {
		t.Fatalf("GetTarget(\"simple\") error = %v", err)
	}
	if simpleProfile.Name != "Simple Test - Just Two Requests" {
		t.Errorf("simple profile Name = %q, want %q", simpleProfile.Name, "Simple Test - Just Two Requests")
	}
}
