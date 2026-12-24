package benchmark

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dotvezz/cacheProxyBench/profiles"
)

func TestParseLocalTargetPort(t *testing.T) {
	tests := []struct {
		host     string
		wantPort string
		wantOK   bool
	}{
		{host: "http://127.0.0.1:8080", wantPort: "8080", wantOK: true},
		{host: "http://localhost:8080", wantPort: "8080", wantOK: true},
		{host: "127.0.0.1:8080", wantPort: "8080", wantOK: true},
		{host: "http://[::1]:8080", wantPort: "8080", wantOK: true},
		{host: "http://localhost", wantPort: "80", wantOK: true},
		{host: "https://127.0.0.1", wantPort: "443", wantOK: true},
		{host: "http://192.168.1.50:8080", wantPort: "", wantOK: false},
		{host: "https://cache.example.com:8443", wantPort: "", wantOK: false},
		{host: "", wantPort: "", wantOK: false},
	}

	for _, tt := range tests {
		gotPort, gotOK := parseLocalTargetPort(tt.host)
		if gotOK != tt.wantOK || gotPort != tt.wantPort {
			t.Errorf("parseLocalTargetPort(%q) = (%q, %v), want (%q, %v)", tt.host, gotPort, gotOK, tt.wantPort, tt.wantOK)
		}
	}
}

func TestMatchComposeContainer(t *testing.T) {
	spec, err := parseComposeFile(filepath.Join("..", "compose.yml"))
	if err != nil {
		t.Fatalf("parseComposeFile(../compose.yml) failed: %v", err)
	}
	if spec.Name != "cache-proxy-bench" {
		t.Fatalf("spec.Name = %q, want cache-proxy-bench", spec.Name)
	}

	makeContainer := func(id, project, service, hostPort string, running, podmanLabels bool) inspectedContainer {
		var c inspectedContainer
		c.ID = id
		c.State.Running = running
		c.State.Pid = 12345
		c.Config.Labels = make(map[string]string)
		if podmanLabels {
			c.Config.Labels["io.podman.compose.project"] = project
			c.Config.Labels["io.podman.compose.service"] = service
		} else {
			c.Config.Labels["com.docker.compose.project"] = project
			c.Config.Labels["com.docker.compose.service"] = service
		}
		if hostPort != "" {
			c.NetworkSettings.Ports = map[string][]portBinding{
				"80/tcp": {{HostIP: "0.0.0.0", HostPort: hostPort}},
			}
		}
		return c
	}

	// Case 1: Only mockorigin is running on 8000 while an independent proxy runs natively on 8080.
	onlyOrigin := []inspectedContainer{
		makeContainer("origin-1", "cache-proxy-bench", "mockorigin", "8000", true, false),
	}
	if matched, svc := matchComposeContainer(onlyOrigin, spec, "8080"); matched != nil || svc != "" {
		t.Errorf("expected nil match when only mockorigin (8000) is running, got %+v (%s)", matched, svc)
	}

	// Case 2: Standalone container (not from compose.yml) or foreign project on 8080 must be ignored.
	nonCompose := []inspectedContainer{
		makeContainer("standalone", "", "", "8080", true, false),
		makeContainer("other-proj", "other-project", "varnish", "8080", true, false),
		makeContainer("unknown-svc", "cache-proxy-bench", "not-in-compose", "8080", true, false),
		makeContainer("stopped-svc", "cache-proxy-bench", "varnish", "8080", false, false),
	}
	if matched, svc := matchComposeContainer(nonCompose, spec, "8080"); matched != nil || svc != "" {
		t.Errorf("expected nil match for non-compose/stopped containers, got %+v (%s)", matched, svc)
	}

	// Case 3: Defined compose container publishing 8080 matches (both Docker and Podman labels).
	withProxy := []inspectedContainer{
		makeContainer("origin-1", "cache-proxy-bench", "mockorigin", "8000", true, true),
		makeContainer("mak-1", "cache-proxy-bench", "caddy-mak", "8080", true, true),
	}
	matched, svc := matchComposeContainer(withProxy, spec, "8080")
	if matched == nil || matched.ID != "mak-1" || svc != "caddy-mak" {
		t.Fatalf("expected caddy-mak match, got %+v (service=%q)", matched, svc)
	}

	// Case 4: Podman pod where published port lives on the pod's infra container.
	infra := makeContainer("infra-1", "", "", "8080", true, true)
	infra.Pod = "pod-abc"
	souinInPod := makeContainer("souin-1", "cache-proxy-bench", "caddy-souin", "", true, true)
	souinInPod.Pod = "pod-abc"
	matchedPod, svcPod := matchComposeContainer([]inspectedContainer{infra, souinInPod}, spec, "8080")
	if matchedPod == nil || matchedPod.ID != "souin-1" || svcPod != "caddy-souin" {
		t.Fatalf("expected caddy-souin match via pod infra port, got %+v (service=%q)", matchedPod, svcPod)
	}
}

func TestDiscoverViaCgroupMounts_RootfulPodmanBtrfs(t *testing.T) {
	spec, err := parseComposeFile(filepath.Join("..", "compose.yml"))
	if err != nil {
		t.Fatalf("parseComposeFile(../compose.yml) failed: %v", err)
	}

	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cgroupRoot := filepath.Join(tmp, "cgroup")

	// Simulate btrfs subvolume mountinfo on the host (e.g., subvol=/@root mounted at / on 0:31).
	selfDir := filepath.Join(procRoot, "self")
	if err := os.MkdirAll(selfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	selfMI := "29 1 0:31 /@root / rw,noatime - btrfs /dev/nvme0n1p2 rw,subvol=/@root\n"
	if err := os.WriteFile(filepath.Join(selfDir, "mountinfo"), []byte(selfMI), 0o644); err != nil {
		t.Fatal(err)
	}

	podSlice := filepath.Join(cgroupRoot, "machine.slice", "machine-libpod_pod_e3f84253.slice")
	conmonScope := filepath.Join(podSlice, "libpod-conmon-e4dbd3d7.scope")
	souinLeaf := filepath.Join(podSlice, "libpod-e4dbd3d7.scope", "container")
	unrelatedLeaf := filepath.Join(podSlice, "libpod-99999999.scope", "container")

	for _, dir := range []string{conmonScope, souinLeaf, unrelatedLeaf} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 50000\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte("20971520\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// PID 7001: unrelated container on port 8080 (must not match).
	if err := os.WriteFile(filepath.Join(unrelatedLeaf, "cgroup.procs"), []byte("7001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(procRoot, "7001"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "7001", "mountinfo"), []byte(
		"900 899 0:31 /@root/tmp/other.conf /etc/caddy/Caddyfile ro - btrfs /dev/nvme0n1p2 rw\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// PID 7002: rootful Podman caddy-souin container bind-mounting ./containers/caddy-souin/Caddyfile.
	if err := os.WriteFile(filepath.Join(souinLeaf, "cgroup.procs"), []byte("7002\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(procRoot, "7002"), 0o755); err != nil {
		t.Fatal(err)
	}
	caddyfileAbs := filepath.ToSlash(filepath.Join(spec.composeDir, "containers", "caddy-souin", "Caddyfile"))
	souinMI := fmt.Sprintf(
		"910 909 0:31 /@root%s /etc/caddy/Caddyfile ro,noatime - btrfs /dev/nvme0n1p2 rw,subvol=/@root\n",
		caddyfileAbs,
	)
	if err := os.WriteFile(filepath.Join(procRoot, "7002", "mountinfo"), []byte(souinMI), 0o644); err != nil {
		t.Fatal(err)
	}

	gotSvc, gotDir, ok := discoverViaCgroupMounts(cgroupRoot, procRoot, spec, "8080")
	if !ok || gotSvc != "caddy-souin" || gotDir != souinLeaf {
		t.Fatalf("discoverViaCgroupMounts = (%q, %q, %v), want (\"caddy-souin\", %q, true)", gotSvc, gotDir, ok, souinLeaf)
	}

	// Also verify resolveCgroupV2Dir finds pod-nested libpod scopes even when /proc/<pid>/cgroup is absent.
	resolvedDir, ok := resolveCgroupV2Dir(cgroupRoot, procRoot, 0, "e4dbd3d7")
	if !ok || resolvedDir != souinLeaf {
		t.Fatalf("resolveCgroupV2Dir pod slice = (%q, %v), want (%q, true)", resolvedDir, ok, souinLeaf)
	}

	// Querying a port not declared by caddy-souin must not match.
	if svc, _, ok := discoverViaCgroupMounts(cgroupRoot, procRoot, spec, "9090"); ok || svc != "" {
		t.Errorf("expected no match on port 9090, got service=%q", svc)
	}
}

func TestResolveAndSampleCgroupV2(t *testing.T) {
	if rel, ok := parseProcCgroupV2Path("0::/\n"); ok || rel != "" {
		t.Fatalf("expected host root cgroup 0::/ to be rejected, got (%q, %v)", rel, ok)
	}

	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cgroupRoot := filepath.Join(tmp, "cgroup")

	const (
		pid     = 4242
		relPath = "/user.slice/libpod-abc123.scope/container"
	)

	pidDir := filepath.Join(procRoot, "4242")
	cgDir := filepath.Join(cgroupRoot, filepath.FromSlash(relPath))
	if err := os.MkdirAll(pidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(pidDir, "cgroup"), []byte("0::"+relPath+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeCgroupFiles := func(usageUsec, memCurrent, anon, shmem, file, inactiveFile uint64) {
		t.Helper()
		cpuStat := fmt.Sprintf("usage_usec %d\nuser_usec %d\nsystem_usec 0\n", usageUsec, usageUsec)
		memCur := fmt.Sprintf("%d\n", memCurrent)
		memStat := fmt.Sprintf("anon %d\nshmem %d\nfile %d\ninactive_file %d\n", anon, shmem, file, inactiveFile)
		if err := os.WriteFile(filepath.Join(cgDir, "cpu.stat"), []byte(cpuStat), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cgDir, "memory.current"), []byte(memCur), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cgDir, "memory.stat"), []byte(memStat), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Initial baseline: 1,000,000 usec CPU, 100 MiB total (10 MiB inactive_file -> 90 MiB working set).
	const mib = 1024 * 1024
	writeCgroupFiles(1_000_000, 100*mib, 60*mib, 20*mib, 30*mib, 10*mib)

	resolved, ok := resolveCgroupV2Dir(cgroupRoot, procRoot, pid, "abc123")
	if !ok || resolved != cgDir {
		t.Fatalf("resolveCgroupV2Dir = (%q, %v), want (%q, true)", resolved, ok, cgDir)
	}

	tl := NewTimeline(4)
	cancelCh := make(chan struct{})
	startTime := time.Now()
	stop := startCgroupSampler("caddy-mak", resolved, startTime, 25*time.Millisecond, tl, cancelCh)

	// Simulate 50ms of 1-core busy CPU (+50,000 usec) and increased memory (120 MiB total, 10 MiB inactive -> 110 MiB).
	time.Sleep(15 * time.Millisecond)
	writeCgroupFiles(1_050_000, 120*mib, 80*mib, 20*mib, 30*mib, 10*mib)
	time.Sleep(50 * time.Millisecond)
	stop()

	if tl.TargetContainer() != "caddy-mak" {
		t.Errorf("TargetContainer() = %q, want caddy-mak", tl.TargetContainer())
	}
	if !tl.HasResourceMetrics() {
		t.Fatalf("expected resource samples to be recorded")
	}

	samples := tl.ResourceSamples()
	last := samples[len(samples)-1]
	if last.MemoryBytes != 110*mib || last.TotalBytes != 120*mib || last.AnonBytes != 80*mib || last.ShmBytes != 20*mib {
		t.Errorf("unexpected memory fields in last sample: %+v", last)
	}
	if tl.PeakCPU() <= 0 {
		t.Errorf("expected positive PeakCPU(), got %v (samples=%+v)", tl.PeakCPU(), samples)
	}
	if tl.PeakMemory() != 110*mib {
		t.Errorf("PeakMemory() = %d, want %d", tl.PeakMemory(), 110*mib)
	}
}

func TestUnixSocketDiscoveryAndStatsFallback(t *testing.T) {
	// Use a short socket path inside /tmp to stay well below UNIX_PATH_MAX (108 bytes).
	sockDir, err := os.MkdirTemp("/tmp", "cpb-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "docker.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	defer ln.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "cid1"}})
	})
	mux.HandleFunc("/containers/cid1/json", func(w http.ResponseWriter, r *http.Request) {
		var ic inspectedContainer
		ic.ID = "cid1"
		ic.State.Running = true
		ic.State.Pid = 999
		ic.Config.Labels = map[string]string{
			"com.docker.compose.project": "cache-proxy-bench",
			"com.docker.compose.service": "varnish",
		}
		ic.NetworkSettings.Ports = map[string][]portBinding{
			"80/tcp": {{HostIP: "0.0.0.0", HostPort: "8080"}},
		}
		_ = json.NewEncoder(w).Encode(ic)
	})
	mux.HandleFunc("/containers/cid1/stats", func(w http.ResponseWriter, r *http.Request) {
		var frame dockerStatsFrame
		frame.CPUStats.OnlineCPUs = 4
		frame.PreCPUStats.CPUUsage.TotalUsage = 100_000_000
		frame.PreCPUStats.SystemCPUUsage = 1_000_000_000
		frame.CPUStats.CPUUsage.TotalUsage = 150_000_000  // +50ms
		frame.CPUStats.SystemCPUUsage = 1_400_000_000     // +400ms across 4 CPUs -> 50% of 1 core
		frame.MemoryStats.Usage = 64 * 1024 * 1024
		frame.MemoryStats.Stats = map[string]uint64{
			"anon":          48 * 1024 * 1024,
			"inactive_file": 4 * 1024 * 1024,
		}
		_ = json.NewEncoder(w).Encode(frame)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	cs, err := inspectContainersViaSocket(context.Background(), sockPath)
	if err != nil || len(cs) != 1 || cs[0].ID != "cid1" {
		t.Fatalf("inspectContainersViaSocket = (%+v, %v), want 1 container cid1", cs, err)
	}

	var tl Timeline // zero-value Timeline (as used by ui.runner)
	cancelCh := make(chan struct{})
	stop := startSocketStatsSampler("varnish", sockPath, "cid1", time.Now(), &tl, cancelCh)
	time.Sleep(40 * time.Millisecond)
	stop()

	if !tl.HasResourceMetrics() || tl.TargetContainer() != "varnish" {
		t.Fatalf("expected varnish resource metrics from socket stream, got container=%q samples=%v", tl.TargetContainer(), tl.ResourceSamples())
	}
	if gotCPU := tl.AvgCPU(); gotCPU < 49.9 || gotCPU > 50.1 {
		t.Errorf("AvgCPU() = %v, want ~50.0", gotCPU)
	}
	if gotMem := tl.PeakMemory(); gotMem != 60*1024*1024 {
		t.Errorf("PeakMemory() = %d, want %d", gotMem, 60*1024*1024)
	}
}

func TestRun_IndependentProxyIgnoresMetrics(t *testing.T) {
	// Independent in-process HTTP server on an ephemeral port (not a compose container).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	prevHost := *host
	*host = srv.URL
	defer func() {
		*host = prevHost
	}()

	p := profiles.Profile{
		Name: "independent target",
		Tracks: []profiles.Track{
			{
				From:  0,
				To:    200 * time.Millisecond,
				RPS:   10,
				Paths: []string{"/small_css"},
			},
		},
	}

	tl := NewTimeline(p.PlannedRequestCount())
	Run(p, tl).Wait()

	if tl.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", tl.Len())
	}
	if tl.HasResourceMetrics() || tl.TargetContainer() != "" || len(tl.ResourceSamples()) != 0 {
		t.Errorf("expected no resource metrics for independent non-compose server, got container=%q samples=%+v", tl.TargetContainer(), tl.ResourceSamples())
	}
}
