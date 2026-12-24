package main

import (
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dotvezz/cacheProxyBench/throttle"
)

//go:embed responses
var responseFS embed.FS

type mockResponse struct {
	status  int
	headers http.Header
	body    []byte
}

type serverConfig struct {
	port    string
	latency time.Duration
	speed   throttle.Speed
}

var (
	responses     = make(map[string]*mockResponse)
	requestCount  uint64
	originLatency time.Duration
	originSpeed   throttle.Speed
)

func parseConfig(getenv func(string) string) (serverConfig, error) {
	cfg := serverConfig{
		port: strings.TrimSpace(getenv("PORT")),
	}
	if cfg.port == "" {
		cfg.port = "80"
	}

	if rawLatency := strings.TrimSpace(getenv("LATENCY")); rawLatency != "" {
		d, err := time.ParseDuration(rawLatency)
		if err != nil {
			return cfg, fmt.Errorf("invalid LATENCY %q: %w", rawLatency, err)
		}
		if d < 0 {
			return cfg, fmt.Errorf("invalid LATENCY %q: latency cannot be negative", rawLatency)
		}
		cfg.latency = d
	}

	if rawSpeed := strings.TrimSpace(getenv("SPEED")); rawSpeed != "" {
		s, err := throttle.ParseSpeed(rawSpeed)
		if err != nil {
			return cfg, fmt.Errorf("invalid SPEED %q: %w", rawSpeed, err)
		}
		cfg.speed = s
	}

	return cfg, nil
}

func main() {
	if err := loadResponses(); err != nil {
		log.Fatalf("Failed to load mock responses: %v", err)
	}

	cfg, err := parseConfig(os.Getenv)
	if err != nil {
		log.Fatalf("Failed to parse server configuration: %v", err)
	}
	originLatency = cfg.latency
	originSpeed = cfg.speed

	addr := ":" + cfg.port

	http.HandleFunc("/_requests", handleRequestsEndpoint)
	http.HandleFunc("/", handleRequest)

	log.Printf(
		"Mock origin server listening on %s (%d endpoints loaded, latency=%s, speed=%s)...",
		addr, len(responses), originLatency, originSpeed,
	)
	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}

func handleRequestsEndpoint(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		count := atomic.LoadUint64(&requestCount)
		fmt.Fprintf(w, "{\"count\":%d}\n", count)
	case http.MethodDelete:
		atomic.StoreUint64(&requestCount, 0)
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, `{"count":0,"message":"counter reset"}`)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func loadResponses() error {
	return fs.WalkDir(responseFS, "responses", func(filePath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}

		// Check if this directory represents a response node (has body, headers, or status)
		bodyBytes, bodyErr := responseFS.ReadFile(path.Join(filePath, "body"))
		headersBytes, headersErr := responseFS.ReadFile(path.Join(filePath, "headers"))
		statusBytes, statusErr := responseFS.ReadFile(path.Join(filePath, "status"))

		if bodyErr != nil && headersErr != nil && statusErr != nil {
			return nil
		}

		relPath := strings.TrimPrefix(filePath, "responses")
		relPath = strings.Trim(relPath, "/")
		parts := strings.SplitN(relPath, "/", 2)
		if len(parts) < 1 || parts[0] == "" {
			return nil
		}

		method := strings.ToUpper(parts[0])
		reqPath := "/"
		if len(parts) > 1 {
			reqPath = "/" + parts[1]
		}

		// Parse status code
		statusCode := http.StatusOK
		if statusErr == nil {
			if s, err := strconv.Atoi(strings.TrimSpace(string(statusBytes))); err == nil {
				statusCode = s
			}
		}

		// Parse headers
		header := make(http.Header)
		if headersErr == nil {
			lines := strings.Split(string(headersBytes), "\n")
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				if k, v, ok := strings.Cut(line, ":"); ok {
					header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
				}
			}
		}

		// Calculate Content-Length if missing
		if header.Get("Content-Length") == "" && len(bodyBytes) > 0 {
			header.Set("Content-Length", strconv.Itoa(len(bodyBytes)))
		}

		key := fmt.Sprintf("%s %s", method, reqPath)
		responses[key] = &mockResponse{
			status:  statusCode,
			headers: header,
			body:    bodyBytes,
		}

		log.Printf("Registered mock endpoint: %s %s [status=%d, body_bytes=%d]", method, reqPath, statusCode, len(bodyBytes))
		return nil
	})
}

func handleRequest(w http.ResponseWriter, r *http.Request) {
	serveRequest(w, r, originLatency, originSpeed)
}

func serveRequest(w http.ResponseWriter, r *http.Request, latency time.Duration, speed throttle.Speed) {
	cleanPath := path.Clean(r.URL.Path)
	if cleanPath == "/_requests" {
		handleRequestsEndpoint(w, r)
		return
	}

	atomic.AddUint64(&requestCount, 1)

	if latency > 0 {
		timer := time.NewTimer(latency)
		select {
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			return
		}
	}

	lookupMethod := r.Method
	if lookupMethod == http.MethodHead {
		lookupMethod = http.MethodGet
	}
	key := fmt.Sprintf("%s %s", lookupMethod, cleanPath)

	resp, ok := responses[key]
	if !ok {
		if strings.HasSuffix(cleanPath, "/") && len(cleanPath) > 1 {
			key = fmt.Sprintf("%s %s", lookupMethod, strings.TrimSuffix(cleanPath, "/"))
			resp, ok = responses[key]
		}
	}

	if !ok {
		http.NotFound(w, r)
		return
	}

	for k, vv := range resp.headers {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}

	w.WriteHeader(resp.status)
	if r.Method != http.MethodHead && len(resp.body) > 0 {
		var flush func()
		if f, ok := w.(http.Flusher); ok {
			flush = f.Flush
		}
		_, _ = throttle.WriteBytes(r.Context(), w, resp.body, speed, flush)
	}
}
