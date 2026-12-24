package benchmark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-yaml"
)

const resourceSampleInterval = 100 * time.Millisecond

type composeServiceSpec struct {
	Ports   []any `yaml:"ports"`
	Volumes []any `yaml:"volumes"`
}

type composeBindMount struct {
	hostSource      string
	containerTarget string
}

type composeSpec struct {
	Name         string                        `yaml:"name"`
	TesterCPUSet string                        `yaml:"x-tester-cpuset"`
	Services     map[string]composeServiceSpec `yaml:"services"`
	composeDir   string
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type inspectedContainer struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	Pod   string `json:"Pod"`
	State struct {
		Running bool `json:"Running"`
		Pid     int  `json:"Pid"`
	} `json:"State"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode  string                   `json:"NetworkMode"`
		PortBindings map[string][]portBinding `json:"PortBindings"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]portBinding `json:"Ports"`
	} `json:"NetworkSettings"`
}

type cgroupSnapshot struct {
	takenAt           time.Time
	usageUsec         uint64
	totalBytes        uint64
	memoryBytes       uint64
	anonBytes         uint64
	shmBytes          uint64
	fileBytes         uint64
	inactiveFileBytes uint64
}

type targetContainerSampler struct {
	service    string
	id         string
	cgroupDir  string
	socketPath string
}

// discoverTargetSampler checks whether targetHost points to a running local container
// defined in compose.yml. If not found (e.g., an independent proxy process or remote host),
// it returns nil so resource metrics are cleanly ignored.
func discoverTargetSampler(targetHost string) *targetContainerSampler {
	targetPort, ok := parseLocalTargetPort(targetHost)
	if !ok {
		return nil
	}

	spec, ok := findAndLoadComposeSpec()
	if !ok || len(spec.Services) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	containers, sockPath := listRunningContainers(ctx)
	if matched, service := matchComposeContainer(containers, spec, targetPort); matched != nil {
		if dir, ok := resolveCgroupV2Dir("/sys/fs/cgroup", "/proc", matched.State.Pid, matched.ID); ok {
			return &targetContainerSampler{
				service:   service,
				id:        matched.ID,
				cgroupDir: dir,
			}
		}
		if sockPath != "" {
			return &targetContainerSampler{
				service:    service,
				id:         matched.ID,
				socketPath: sockPath,
			}
		}
	}

	// Fallback for rootful containers (e.g. `sudo podman ...`) when the benchmark itself
	// runs unprivileged: world-readable cgroup v2 + /proc/<pid>/mountinfo bind-mount matching
	// identifies the exact compose.yml service without requiring sudo on the benchmark.
	if service, cgroupDir, ok := discoverViaCgroupMounts("/sys/fs/cgroup", "/proc", spec, targetPort); ok {
		return &targetContainerSampler{
			service:   service,
			cgroupDir: cgroupDir,
		}
	}

	return nil
}

// parseLocalTargetPort extracts the target TCP port when rawHost refers to a local/loopback address.
func parseLocalTargetPort(rawHost string) (string, bool) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		return "", false
	}
	if !strings.Contains(rawHost, "://") {
		rawHost = "http://" + rawHost
	}

	u, err := url.Parse(rawHost)
	if err != nil || u.Host == "" {
		return "", false
	}

	hostname := u.Hostname()
	if !isLocalHostname(hostname) {
		return "", false
	}

	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		default:
			port = "80"
		}
	}
	return port, true
}

func isLocalHostname(hostname string) bool {
	if hostname == "" || strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func findAndLoadComposeSpec() (composeSpec, bool) {
	var roots []string
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	if exe, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Dir(exe))
	}

	candidates := []string{"compose.yml", "compose.yaml"}
	visited := make(map[string]bool)

	for _, start := range roots {
		dir := start
		for range 5 {
			if visited[dir] {
				break
			}
			visited[dir] = true

			for _, name := range candidates {
				full := filepath.Join(dir, name)
				if spec, err := parseComposeFile(full); err == nil {
					return spec, true
				}
			}

			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}

	return composeSpec{}, false
}

func parseComposeFile(path string) (composeSpec, error) {
	absPath, err := filepath.Abs(path)
	if err == nil {
		path = absPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return composeSpec{}, err
	}
	dir := filepath.Dir(path)
	spec, err := parseComposeBytes(data, filepath.Base(dir))
	if err != nil {
		return composeSpec{}, err
	}
	spec.composeDir = dir
	return spec, nil
}

func parseComposeBytes(data []byte, fallbackProject string) (composeSpec, error) {
	var spec composeSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return composeSpec{}, err
	}
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" {
		spec.Name = strings.ToLower(strings.TrimSpace(fallbackProject))
	}
	if len(spec.Services) == 0 {
		return composeSpec{}, errors.New("no services in compose file")
	}
	return spec, nil
}

func matchComposeContainer(containers []inspectedContainer, spec composeSpec, targetPort string) (*inspectedContainer, string) {
	// Index pod-level port bindings in case Podman published ports on a shared pod infra container.
	podHasPort := make(map[string]bool)
	for i := range containers {
		c := &containers[i]
		if c.Pod != "" && c.State.Running && containerPublishesPort(c, targetPort) {
			podHasPort[c.Pod] = true
		}
	}

	for i := range containers {
		c := &containers[i]
		if !c.State.Running {
			continue
		}

		project := firstNonEmpty(
			c.Config.Labels["com.docker.compose.project"],
			c.Config.Labels["io.podman.compose.project"],
		)
		service := firstNonEmpty(
			c.Config.Labels["com.docker.compose.service"],
			c.Config.Labels["io.podman.compose.service"],
		)

		if project == "" || service == "" {
			continue
		}
		if spec.Name != "" && !strings.EqualFold(project, spec.Name) {
			continue
		}
		svcSpec, ok := spec.Services[service]
		if !ok {
			continue
		}
		if containerPublishesPort(c, targetPort) {
			return c, service
		}
		if c.Pod != "" && podHasPort[c.Pod] && serviceDeclaresHostPort(svcSpec, targetPort) {
			return c, service
		}
	}
	return nil, ""
}

func containerPublishesPort(c *inspectedContainer, targetPort string) bool {
	for _, bindings := range c.NetworkSettings.Ports {
		for _, b := range bindings {
			if strings.TrimSpace(b.HostPort) == targetPort {
				return true
			}
		}
	}
	for _, bindings := range c.HostConfig.PortBindings {
		for _, b := range bindings {
			if strings.TrimSpace(b.HostPort) == targetPort {
				return true
			}
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func serviceDeclaresHostPort(svc composeServiceSpec, targetPort string) bool {
	for _, raw := range svc.Ports {
		if parseComposePublishedPort(raw) == targetPort {
			return true
		}
	}
	return false
}

func parseComposePublishedPort(raw any) string {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if idx := strings.IndexByte(s, '/'); idx >= 0 {
			s = s[:idx]
		}
		// Handle IPv6 host address like "[::1]:8080:80".
		if strings.HasPrefix(s, "[") {
			if closeIdx := strings.Index(s, "]:"); closeIdx >= 0 {
				s = s[closeIdx+2:]
			}
		}
		parts := strings.Split(s, ":")
		switch len(parts) {
		case 2:
			return strings.TrimSpace(parts[0])
		case 3:
			return strings.TrimSpace(parts[1])
		}
	case map[string]any:
		if pub, ok := v["published"]; ok && pub != nil {
			return strings.TrimSpace(fmt.Sprint(pub))
		}
	}
	return ""
}

type resolvedBindMount struct {
	hostSource      string
	dev             string
	fsSubPath       string
	containerTarget string
}

type mountInfoEntry struct {
	dev        string
	root       string
	mountPoint string
}

// discoverViaCgroupMounts locates a running rootful Podman or Docker container defined in
// compose.yml even when the benchmark runs without sudo, by matching world-readable cgroup v2
// PIDs and /proc/<pid>/mountinfo bind mounts against the compose service's declared volumes.
func discoverViaCgroupMounts(cgroupRoot, procRoot string, spec composeSpec, targetPort string) (string, string, bool) {
	if spec.composeDir == "" || len(spec.Services) == 0 {
		return "", "", false
	}

	var selfMounts []mountInfoEntry
	if data, err := os.ReadFile(filepath.Join(procRoot, "self", "mountinfo")); err == nil {
		selfMounts = parseMountInfo(string(data))
	}

	type candidateService struct {
		name   string
		mounts []resolvedBindMount
	}
	var candidates []candidateService

	for svcName, svcSpec := range spec.Services {
		if !serviceDeclaresHostPort(svcSpec, targetPort) {
			continue
		}
		rawMounts := extractServiceBindMounts(svcSpec, spec.composeDir)
		if len(rawMounts) == 0 {
			continue
		}
		resolved := make([]resolvedBindMount, 0, len(rawMounts))
		for _, m := range rawMounts {
			rm := resolvedBindMount{
				hostSource:      m.hostSource,
				containerTarget: m.containerTarget,
			}
			if dev, fsPath, ok := resolveHostPathInMountInfo(m.hostSource, selfMounts); ok {
				rm.dev = dev
				rm.fsSubPath = fsPath
			}
			resolved = append(resolved, rm)
		}
		candidates = append(candidates, candidateService{
			name:   svcName,
			mounts: resolved,
		})
	}

	if len(candidates) == 0 {
		return "", "", false
	}

	for _, cgDir := range findCandidateContainerCgroups(cgroupRoot) {
		pids := readCgroupPIDs(cgDir)
		if len(pids) == 0 {
			continue
		}
		if _, err := readCgroupSnapshot(cgDir); err != nil {
			continue
		}

		for _, pid := range pids {
			miBytes, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "mountinfo"))
			if err != nil {
				continue
			}
			entries := parseMountInfo(string(miBytes))
			for _, cand := range candidates {
				if containerMountsMatchService(entries, cand.mounts) {
					return cand.name, cgDir, true
				}
			}
		}
	}

	return "", "", false
}

func extractServiceBindMounts(svc composeServiceSpec, composeDir string) []composeBindMount {
	var out []composeBindMount
	for _, raw := range svc.Volumes {
		var src, dst string
		switch v := raw.(type) {
		case string:
			parts := strings.Split(v, ":")
			if len(parts) >= 2 {
				src = strings.TrimSpace(parts[0])
				dst = strings.TrimSpace(parts[1])
			}
		case map[string]any:
			if t, ok := v["type"].(string); ok && t != "" && t != "bind" {
				continue
			}
			if s, ok := v["source"].(string); ok {
				src = strings.TrimSpace(s)
			}
			if t, ok := v["target"].(string); ok {
				dst = strings.TrimSpace(t)
			}
		}

		if src == "" || dst == "" {
			continue
		}
		// Only match explicit host filesystem paths, not named volumes.
		if !strings.HasPrefix(src, ".") && !strings.HasPrefix(src, "/") && !strings.HasPrefix(src, "~") {
			continue
		}
		if strings.HasPrefix(src, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				src = filepath.Join(home, src[2:])
			}
		} else if !filepath.IsAbs(src) {
			src = filepath.Join(composeDir, src)
		}
		if resolved, err := filepath.EvalSymlinks(src); err == nil {
			src = resolved
		} else {
			src = filepath.Clean(src)
		}
		out = append(out, composeBindMount{
			hostSource:      filepath.ToSlash(src),
			containerTarget: filepath.ToSlash(filepath.Clean(dst)),
		})
	}
	return out
}

func findCandidateContainerCgroups(cgroupRoot string) []string {
	patterns := []string{
		// Rootful Podman (direct and pod-nested)
		filepath.Join(cgroupRoot, "machine.slice", "libpod-*.scope"),
		filepath.Join(cgroupRoot, "machine.slice", "*", "libpod-*.scope"),
		// Rootful Docker (systemd and cgroupfs)
		filepath.Join(cgroupRoot, "system.slice", "docker-*.scope"),
		filepath.Join(cgroupRoot, "docker", "*"),
		// Rootless Podman & Docker
		filepath.Join(cgroupRoot, "user.slice", "*", "*", "user.slice", "libpod-*.scope"),
		filepath.Join(cgroupRoot, "user.slice", "*", "*", "user.slice", "*", "libpod-*.scope"),
		filepath.Join(cgroupRoot, "user.slice", "*", "*", "user.slice", "docker-*.scope"),
	}

	var dirs []string
	seen := make(map[string]bool)
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, m := range matches {
			base := filepath.Base(m)
			if strings.HasPrefix(base, "libpod-conmon-") {
				continue
			}
			info, err := os.Stat(m)
			if err != nil || !info.IsDir() {
				continue
			}
			// Under cgroup v2, Podman places the container's processes inside the leaf "container" sub-cgroup.
			leaf := filepath.Join(m, "container")
			if linfo, err := os.Stat(leaf); err == nil && linfo.IsDir() {
				m = leaf
			}
			if !seen[m] {
				seen[m] = true
				dirs = append(dirs, m)
			}
		}
	}
	return dirs
}

func readCgroupPIDs(cgDir string) []int {
	data, err := os.ReadFile(filepath.Join(cgDir, "cgroup.procs"))
	if err != nil {
		return nil
	}
	var pids []int
	for _, field := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(field); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func parseMountInfo(content string) []mountInfoEntry {
	lines := strings.Split(content, "\n")
	entries := make([]mountInfoEntry, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		entries = append(entries, mountInfoEntry{
			dev:        fields[2],
			root:       unescapeMountPath(fields[3]),
			mountPoint: unescapeMountPath(fields[4]),
		})
	}
	return entries
}

func unescapeMountPath(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	r := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return r.Replace(s)
}

func resolveHostPathInMountInfo(hostPath string, selfMounts []mountInfoEntry) (dev, fsSubPath string, ok bool) {
	if len(selfMounts) == 0 {
		return "", "", false
	}
	cleanHost := filepath.ToSlash(filepath.Clean(hostPath))
	bestLen := -1
	var best mountInfoEntry

	for _, e := range selfMounts {
		mp := e.mountPoint
		if mp == "/" || cleanHost == mp || strings.HasPrefix(cleanHost, strings.TrimRight(mp, "/")+"/") {
			if len(mp) >= bestLen {
				bestLen = len(mp)
				best = e
			}
		}
	}
	if bestLen < 0 {
		return "", "", false
	}

	rel := strings.TrimPrefix(cleanHost, best.mountPoint)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return best.dev, best.root, true
	}
	if best.root == "/" {
		return best.dev, "/" + rel, true
	}
	return best.dev, strings.TrimRight(best.root, "/") + "/" + rel, true
}

func containerMountsMatchService(entries []mountInfoEntry, mounts []resolvedBindMount) bool {
	for _, want := range mounts {
		matched := false
		for _, e := range entries {
			if e.mountPoint != want.containerTarget {
				continue
			}
			if want.dev != "" && e.dev == want.dev && e.root == want.fsSubPath {
				matched = true
				break
			}
			if e.root == want.hostSource {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return len(mounts) > 0
}

func listRunningContainers(ctx context.Context) ([]inspectedContainer, string) {
	var (
		all         []inspectedContainer
		seenIDs     = make(map[string]bool)
		matchedSock string
	)

	addUnique := func(cs []inspectedContainer) {
		for _, c := range cs {
			if c.ID == "" || seenIDs[c.ID] {
				continue
			}
			seenIDs[c.ID] = true
			all = append(all, c)
		}
	}

	for _, sock := range candidateContainerSockets() {
		info, err := os.Stat(sock)
		if err != nil || (info.Mode()&os.ModeSocket) == 0 {
			continue
		}
		if cs, err := inspectContainersViaSocket(ctx, sock); err == nil && len(cs) > 0 {
			addUnique(cs)
			if matchedSock == "" {
				matchedSock = sock
			}
		}
	}

	// Query both podman and docker CLIs (deduplicating resolved binary paths, e.g. podman-docker)
	// so an idle Docker daemon never masks running Podman containers or vice versa.
	seenBins := make(map[string]bool)
	for _, bin := range []string{"podman", "docker"} {
		path, err := exec.LookPath(bin)
		if err != nil {
			continue
		}
		realBin := path
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			realBin = resolved
		}
		if seenBins[realBin] {
			continue
		}
		seenBins[realBin] = true

		if cs, err := inspectContainersViaCLI(ctx, path); err == nil && len(cs) > 0 {
			addUnique(cs)
		}
	}

	return all, matchedSock
}

func candidateContainerSockets() []string {
	var socks []string
	if dh := strings.TrimSpace(os.Getenv("DOCKER_HOST")); strings.HasPrefix(dh, "unix://") {
		socks = append(socks, strings.TrimPrefix(dh, "unix://"))
	}
	socks = append(socks, "/var/run/docker.sock")
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		socks = append(socks,
			filepath.Join(xdg, "docker.sock"),
			filepath.Join(xdg, "podman", "podman.sock"),
		)
	}
	socks = append(socks, "/run/podman/podman.sock")
	return socks
}

func newUnixHTTPClient(sockPath string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 500 * time.Millisecond}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func inspectContainersViaSocket(ctx context.Context, sockPath string) ([]inspectedContainer, error) {
	client := newUnixHTTPClient(sockPath, 500*time.Millisecond)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/containers/json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var summaries []struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&summaries); err != nil {
		return nil, err
	}
	if len(summaries) == 0 {
		return nil, nil
	}

	out := make([]inspectedContainer, 0, len(summaries))
	for _, s := range summaries {
		if s.ID == "" {
			continue
		}
		ireq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/containers/"+s.ID+"/json", nil)
		if err != nil {
			continue
		}
		iresp, err := client.Do(ireq)
		if err != nil {
			continue
		}
		var ic inspectedContainer
		decodeErr := json.NewDecoder(iresp.Body).Decode(&ic)
		_ = iresp.Body.Close()
		if decodeErr == nil {
			out = append(out, ic)
		}
	}
	return out, nil
}

func inspectContainersViaCLI(ctx context.Context, bin string) ([]inspectedContainer, error) {
	psOut, err := exec.CommandContext(ctx, bin, "ps", "-q", "--filter", "status=running").Output()
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(psOut))
	if len(ids) == 0 {
		return nil, nil
	}

	args := append([]string{"inspect"}, ids...)
	inspectOut, err := exec.CommandContext(ctx, bin, args...).Output()
	if err != nil {
		return nil, err
	}

	var containers []inspectedContainer
	if err := json.Unmarshal(inspectOut, &containers); err != nil {
		return nil, err
	}
	return containers, nil
}

func resolveCgroupV2Dir(cgroupRoot, procRoot string, pid int, containerID string) (string, bool) {
	var candidates []string

	if pid > 0 {
		if data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cgroup")); err == nil {
			if rel, ok := parseProcCgroupV2Path(string(data)); ok {
				candidates = append(candidates, filepath.Join(cgroupRoot, strings.TrimPrefix(rel, "/")))
			}
		}
	}

	if containerID != "" {
		uid := os.Getuid()
		userSlice := filepath.Join(
			cgroupRoot,
			"user.slice",
			fmt.Sprintf("user-%d.slice", uid),
			fmt.Sprintf("user@%d.service", uid),
			"user.slice",
		)
		candidates = append(candidates,
			filepath.Join(cgroupRoot, "system.slice", "docker-"+containerID+".scope"),
			filepath.Join(cgroupRoot, "docker", containerID),
			filepath.Join(cgroupRoot, "machine.slice", "libpod-"+containerID+".scope", "container"),
			filepath.Join(cgroupRoot, "machine.slice", "libpod-"+containerID+".scope"),
			filepath.Join(userSlice, "libpod-"+containerID+".scope", "container"),
			filepath.Join(userSlice, "libpod-"+containerID+".scope"),
			filepath.Join(userSlice, "docker-"+containerID+".scope"),
		)
		// Podman Compose places containers inside pod sub-slices such as
		// machine.slice/machine-libpod_pod_<podID>.slice/libpod-<containerID>.scope/container.
		for _, pattern := range []string{
			filepath.Join(cgroupRoot, "machine.slice", "*", "libpod-"+containerID+".scope", "container"),
			filepath.Join(cgroupRoot, "machine.slice", "*", "libpod-"+containerID+".scope"),
			filepath.Join(userSlice, "*", "libpod-"+containerID+".scope", "container"),
			filepath.Join(userSlice, "*", "libpod-"+containerID+".scope"),
		} {
			if matches, err := filepath.Glob(pattern); err == nil {
				candidates = append(candidates, matches...)
			}
		}
	}

	for _, dir := range candidates {
		if filepath.Clean(dir) == filepath.Clean(cgroupRoot) {
			continue
		}
		if _, err := readCgroupSnapshot(dir); err == nil {
			return dir, true
		}
	}
	return "", false
}

// parseProcCgroupV2Path extracts the relative cgroup v2 path from /proc/<pid>/cgroup content.
// It rejects "/" so host-root cgroup stats are never mistaken for a container's cgroup.
func parseProcCgroupV2Path(content string) (string, bool) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		rel := strings.TrimSpace(strings.TrimPrefix(line, "0::"))
		if rel == "" || rel == "/" {
			return "", false
		}
		return rel, true
	}
	return "", false
}

func readCgroupSnapshot(dir string) (cgroupSnapshot, error) {
	cpuBytes, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return cgroupSnapshot{}, err
	}
	memCurBytes, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return cgroupSnapshot{}, err
	}
	takenAt := time.Now()

	var (
		usageUsec  uint64
		foundUsage bool
	)
	for _, line := range strings.Split(string(cpuBytes), "\n") {
		key, valStr, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || key != "usage_usec" {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSpace(valStr), 10, 64)
		if err != nil {
			return cgroupSnapshot{}, err
		}
		usageUsec = v
		foundUsage = true
		break
	}
	if !foundUsage {
		return cgroupSnapshot{}, errors.New("usage_usec missing from cpu.stat")
	}

	totalBytes, err := strconv.ParseUint(strings.TrimSpace(string(memCurBytes)), 10, 64)
	if err != nil {
		return cgroupSnapshot{}, err
	}

	snap := cgroupSnapshot{
		takenAt:     takenAt,
		usageUsec:   usageUsec,
		totalBytes:  totalBytes,
		memoryBytes: totalBytes,
	}

	if memStatBytes, err := os.ReadFile(filepath.Join(dir, "memory.stat")); err == nil {
		for _, line := range strings.Split(string(memStatBytes), "\n") {
			key, valStr, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			switch key {
			case "anon":
				snap.anonBytes, _ = strconv.ParseUint(strings.TrimSpace(valStr), 10, 64)
			case "shmem":
				snap.shmBytes, _ = strconv.ParseUint(strings.TrimSpace(valStr), 10, 64)
			case "file":
				snap.fileBytes, _ = strconv.ParseUint(strings.TrimSpace(valStr), 10, 64)
			case "inactive_file":
				snap.inactiveFileBytes, _ = strconv.ParseUint(strings.TrimSpace(valStr), 10, 64)
			}
		}
		if snap.totalBytes > snap.inactiveFileBytes {
			snap.memoryBytes = snap.totalBytes - snap.inactiveFileBytes
		}
	}

	return snap, nil
}

// startResourceSampler begins background CPU/RAM sampling into timeline if sampler is non-nil.
// It returns a stop function that finalizes sampling and blocks until the goroutine exits.
func startResourceSampler(sampler *targetContainerSampler, startTime time.Time, timeline *Timeline, cancelCh <-chan struct{}) func() {
	if sampler == nil || timeline == nil {
		return func() {}
	}

	if sampler.cgroupDir != "" {
		return startCgroupSampler(sampler.service, sampler.cgroupDir, startTime, resourceSampleInterval, timeline, cancelCh)
	}
	if sampler.socketPath != "" {
		return startSocketStatsSampler(sampler.service, sampler.socketPath, sampler.id, startTime, timeline, cancelCh)
	}
	return func() {}
}

func startCgroupSampler(
	service string,
	cgroupDir string,
	startTime time.Time,
	interval time.Duration,
	timeline *Timeline,
	cancelCh <-chan struct{},
) func() {
	prev, err := readCgroupSnapshot(cgroupDir)
	if err != nil {
		return func() {}
	}

	timeline.SetTargetContainer(service)

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	recordDelta := func(minElapsed time.Duration) {
		curr, err := readCgroupSnapshot(cgroupDir)
		if err != nil {
			return
		}
		elapsed := curr.takenAt.Sub(prev.takenAt)
		if elapsed < minElapsed {
			return
		}
		var cpuPct float64
		if usec := elapsed.Microseconds(); usec > 0 && curr.usageUsec >= prev.usageUsec {
			cpuPct = float64(curr.usageUsec-prev.usageUsec) / float64(usec) * 100.0
		}
		timeline.AppendResourceSample(ResourceSample{
			At:          curr.takenAt.Sub(startTime),
			CPUPercent:  cpuPct,
			MemoryBytes: curr.memoryBytes,
			TotalBytes:  curr.totalBytes,
			AnonBytes:   curr.anonBytes,
			ShmBytes:    curr.shmBytes,
			FileBytes:   curr.fileBytes,
		})
		prev = curr
	}

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				recordDelta(time.Millisecond)
			case <-stopCh:
				recordDelta(5 * time.Millisecond)
				return
			case <-cancelCh:
				return
			}
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			close(stopCh)
		})
		<-doneCh
	}
}

type dockerStatsFrame struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint64 `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func startSocketStatsSampler(
	service string,
	sockPath string,
	containerID string,
	startTime time.Time,
	timeline *Timeline,
	cancelCh <-chan struct{},
) func() {
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})

	client := newUnixHTTPClient(sockPath, 0)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/containers/"+containerID+"/stats?stream=true", nil)
	if err != nil {
		cancel()
		return func() {}
	}

	timeline.SetTargetContainer(service)

	go func() {
		defer close(doneCh)
		go func() {
			select {
			case <-cancelCh:
				cancel()
			case <-ctx.Done():
			}
		}()

		resp, err := client.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return
		}

		dec := json.NewDecoder(resp.Body)
		for {
			var frame dockerStatsFrame
			if err := dec.Decode(&frame); err != nil {
				return
			}
			sample, ok := sampleFromDockerStatsFrame(frame, time.Since(startTime))
			if ok {
				timeline.AppendResourceSample(sample)
			}
		}
	}()

	return func() {
		cancel()
		<-doneCh
	}
}

func sampleFromDockerStatsFrame(frame dockerStatsFrame, at time.Duration) (ResourceSample, bool) {
	if frame.MemoryStats.Usage == 0 && frame.CPUStats.SystemCPUUsage == 0 {
		return ResourceSample{}, false
	}

	var cpuPct float64
	if frame.CPUStats.CPUUsage.TotalUsage >= frame.PreCPUStats.CPUUsage.TotalUsage &&
		frame.CPUStats.SystemCPUUsage > frame.PreCPUStats.SystemCPUUsage {
		cpuDelta := float64(frame.CPUStats.CPUUsage.TotalUsage - frame.PreCPUStats.CPUUsage.TotalUsage)
		sysDelta := float64(frame.CPUStats.SystemCPUUsage - frame.PreCPUStats.SystemCPUUsage)
		cpus := float64(frame.CPUStats.OnlineCPUs)
		if cpus <= 0 {
			cpus = 1
		}
		cpuPct = (cpuDelta / sysDelta) * cpus * 100.0
	}

	total := frame.MemoryStats.Usage
	anon := frame.MemoryStats.Stats["anon"]
	shmem := frame.MemoryStats.Stats["shmem"]
	file := frame.MemoryStats.Stats["file"]
	inactiveFile := frame.MemoryStats.Stats["inactive_file"]

	mem := total
	if total > inactiveFile {
		mem = total - inactiveFile
	}

	return ResourceSample{
		At:          at,
		CPUPercent:  cpuPct,
		MemoryBytes: mem,
		TotalBytes:  total,
		AnonBytes:   anon,
		ShmBytes:    shmem,
		FileBytes:   file,
	}, true
}
