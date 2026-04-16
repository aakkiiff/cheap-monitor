package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/mem"
	"github.com/shirou/gopsutil/v3/process"
)

// ─── Configuration ───────────────────────────────────────────────

type Config struct {
	DiscordWebhook  string
	ServerName      string
	Threshold       float64
	MonitorInterval time.Duration
	RequestTimeout  time.Duration
	EndpointURLs    []string
	MaxRetries      int
}

func loadConfig() Config {
	c := Config{
		DiscordWebhook:  getEnv("DISCORD_WEBHOOK_URL", ""),
		ServerName:      getEnv("SERVER_NAME", "Unknown"),
		Threshold:       getEnvFloat("THRESHOLD", 80),
		MonitorInterval: time.Duration(getEnvInt("MONITOR_INTERVAL", 60)) * time.Second,
		RequestTimeout:  time.Duration(getEnvInt("REQUEST_TIMEOUT", 5)) * time.Second,
		MaxRetries:      getEnvInt("MAX_RETRIES", 3),
	}

	raw := strings.TrimSpace(os.Getenv("ENDPOINT_URLS"))
	if raw != "" {
		for _, u := range strings.Split(raw, ",") {
			u = strings.TrimSpace(u)
			if u == "" {
				continue
			}
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				u = "https://" + u
			}
			c.EndpointURLs = append(c.EndpointURLs, u)
		}
	}
	return c
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	var i int
	fmt.Sscanf(v, "%d", &i)
	if i <= 0 {
		return fallback
	}
	return i
}

func getEnvFloat(key string, fallback float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	var f float64
	fmt.Sscanf(v, "%f", &f)
	if f <= 0 {
		return fallback
	}
	return f
}

// ─── Retry ───────────────────────────────────────────────────────

func retry(fn func() error, maxAttempts int, baseDelay time.Duration) error {
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := fn(); err != nil {
			lastErr = err
			if attempt == maxAttempts {
				log.Printf("[ERROR] failed after %d attempts: %s", attempt, err)
				return lastErr
			}
			delay := time.Duration(float64(baseDelay)*math.Pow(2, float64(attempt-1))) + time.Duration(rand.Float64()*500)*time.Millisecond
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
			log.Printf("[WARN] attempt %d/%d failed (%s) — retrying in %.1fs", attempt, maxAttempts, err, delay.Seconds())
			time.Sleep(delay)
			continue
		}
		return nil
	}
	return lastErr
}

// ─── Discord ─────────────────────────────────────────────────────

type Embed struct {
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Color       int               `json:"color"`
	Footer      map[string]string `json:"footer"`
}

func sendDiscordAlert(cfg Config, embeds []Embed) {
	if cfg.DiscordWebhook == "" {
		log.Println("[WARN] DISCORD_WEBHOOK_URL not set — skipping alert")
		return
	}

	payload, _ := json.Marshal(map[string][]Embed{"embeds": embeds})

	err := retry(func() error {
		req, _ := http.NewRequest("POST", cfg.DiscordWebhook, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Chowkidar/1.0")

		c := &http.Client{Timeout: cfg.RequestTimeout}
		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}, cfg.MaxRetries, 1*time.Second)

	if err != nil {
		log.Printf("[ERROR] Discord alert failed: %s", err)
	} else {
		log.Println("[INFO] Discord alert sent")
	}
}

// ─── System Metrics ──────────────────────────────────────────────

type SysMetrics struct {
	CPU     float64
	RAM     float64
	Storage float64
}

func getSystemMetrics() SysMetrics {
	cpuPct, _ := cpu.Percent(0, false)
	var cpuVal float64
	if len(cpuPct) > 0 {
		cpuVal = cpuPct[0]
	}

	memInfo, _ := mem.VirtualMemory()
	var ramVal float64
	if memInfo != nil {
		ramVal = memInfo.UsedPercent
	}

	diskInfo, _ := disk.Usage("/")
	var storageVal float64
	if diskInfo != nil {
		storageVal = diskInfo.UsedPercent
	}

	return SysMetrics{CPU: cpuVal, RAM: ramVal, Storage: storageVal}
}

type SelfMetrics struct {
	CPUPct float64
	RSS_MB float64
}

func getSelfMetrics() SelfMetrics {
	p, _ := process.NewProcess(int32(os.Getpid()))
	cpuPct, _ := p.Percent(0)
	memInfo, _ := p.MemoryInfo()
	var rss float64
	if memInfo != nil {
		rss = float64(memInfo.RSS) / 1024 / 1024
	}
	return SelfMetrics{CPUPct: cpuPct, RSS_MB: rss}
}

func runSystemCheck(cfg Config) {
	metrics := getSystemMetrics()
	log.Printf("[INFO] CPU: %.1f%% | RAM: %.1f%% | Storage: %.1f%%", metrics.CPU, metrics.RAM, metrics.Storage)

	var exceeded []string
	if metrics.CPU >= cfg.Threshold {
		exceeded = append(exceeded, "CPU")
	}
	if metrics.RAM >= cfg.Threshold {
		exceeded = append(exceeded, "RAM")
	}
	if metrics.Storage >= cfg.Threshold {
		exceeded = append(exceeded, "Storage")
	}
	if len(exceeded) == 0 {
		return
	}

	sendDiscordAlert(cfg, []Embed{{
		Title: "System Resource Alert",
		Description: fmt.Sprintf(
			"Threshold exceeded (%.0f%%)\n**CPU:** %.1f%%\n**RAM:** %.1f%%\n**Storage:** %.1f%%",
			cfg.Threshold, metrics.CPU, metrics.RAM, metrics.Storage,
		),
		Color:  16711680,
		Footer: map[string]string{"text": fmt.Sprintf("Server: %s", cfg.ServerName)},
	}})
}

// ─── Endpoint Checker ────────────────────────────────────────────

type EndpointResult struct {
	URL        string
	Healthy    bool
	StatusCode int
	LatencyMs  float64
	Error      string
	Retryable  bool
}

// checkOneEndpoint performs a single HTTP request.
// Returns (result, nil) for any HTTP response — caller decides health, no retry.
// Returns (result, error) for network/DNS/timeout failures — caller retries.
func checkOneEndpoint(targetURL string, timeout time.Duration) (EndpointResult, error) {
	start := time.Now()
	c := &http.Client{Timeout: timeout}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}

	req, err := http.NewRequest("GET", targetURL, nil)
	if err != nil {
		latency := time.Since(start).Seconds() * 1000
		r := EndpointResult{URL: targetURL, LatencyMs: latency, Error: fmt.Sprintf("invalid url: %s", err), Retryable: false}
		return r, fmt.Errorf("invalid url: %s", err)
	}

	resp, err := c.Do(req)
	latency := time.Since(start).Seconds() * 1000

	if err != nil {
		errStr := fmt.Sprintf("network: %s", err)
		if urlErr, ok := err.(*url.Error); ok {
			if urlErr.Timeout() {
				errStr = "timeout"
			}
		}
		r := EndpointResult{URL: targetURL, LatencyMs: latency, Error: errStr, Retryable: true}
		return r, err
	}
	defer resp.Body.Close()

	// Got an HTTP response — classify and return, never retry.
	healthy := resp.StatusCode >= 200 && resp.StatusCode < 400
	var errStr string
	if !healthy {
		errStr = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return EndpointResult{URL: targetURL, Healthy: healthy, StatusCode: resp.StatusCode, LatencyMs: latency, Error: errStr, Retryable: false}, nil
}

func runEndpointChecks(cfg Config) {
	if len(cfg.EndpointURLs) == 0 {
		return
	}

	var results []EndpointResult
	for _, u := range cfg.EndpointURLs {
		var result EndpointResult

		err := retry(func() error {
			var reqErr error
			result, reqErr = checkOneEndpoint(u, cfg.RequestTimeout)
			// Only retry on network/DNS/timeout errors.
			// HTTP responses (any status code) are NOT retried.
			return reqErr
		}, cfg.MaxRetries, 1*time.Second)

		if err != nil {
			// All retries exhausted on a network error
			result.Healthy = false
			result.Retryable = false
			result.Error = "max retries exceeded"
		}
		results = append(results, result)
	}

	var unhealthy []EndpointResult
	for _, r := range results {
		status := "healthy"
		if !r.Healthy {
			status = "unhealthy"
			unhealthy = append(unhealthy, r)
		}
		log.Printf("[INFO] Endpoint %s — %s (code=%d latency=%.1fms error=%s)", r.URL, status, r.StatusCode, r.LatencyMs, r.Error)
	}

	if len(unhealthy) == 0 {
		return
	}

	var lines []string
	for _, r := range unhealthy {
		lines = append(lines, fmt.Sprintf("- **%s** — %s (%.1fms)", r.URL, r.Error, r.LatencyMs))
	}

	sendDiscordAlert(cfg, []Embed{{
		Title:       "Endpoint Alert",
		Description: "The following endpoints are unhealthy:\n" + strings.Join(lines, "\n"),
		Color:       16711680,
		Footer:      map[string]string{"text": fmt.Sprintf("Server: %s", cfg.ServerName)},
	}})
}

// ─── Docker Container Checker (raw HTTP over unix socket) ─────────

type dockerContainer struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	State  string   `json:"State"`
	Status string   `json:"Status"`
}

func dockerHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", "/var/run/docker.sock")
			},
		},
	}
}

func checkContainers() ([]dockerContainer, error) {
	c := dockerHTTPClient()
	resp, err := c.Get("http://localhost/containers/json?all=true")
	if err != nil {
		return nil, fmt.Errorf("docker api: %s", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var all []dockerContainer
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("docker parse: %s", err)
	}

	var bad []dockerContainer
	for _, ctr := range all {
		if ctr.State == "exited" || ctr.State == "dead" || ctr.State == "removing" {
			bad = append(bad, ctr)
			continue
		}
		if strings.Contains(ctr.Status, "unhealthy") {
			bad = append(bad, ctr)
		}
	}
	return bad, nil
}

func runContainerChecks(cfg Config) {
	bad, err := checkContainers()
	if err != nil {
		log.Printf("[ERROR] Container check failed: %s", err)
		return
	}

	for _, c := range bad {
		name := strings.TrimPrefix(c.Names[0], "/")
		log.Printf("[INFO] Container %s — %s", name, c.State)
	}

	if len(bad) == 0 {
		return
	}

	var lines []string
	for _, c := range bad {
		name := strings.TrimPrefix(c.Names[0], "/")
		lines = append(lines, fmt.Sprintf("- **%s** — status: %s, health: %s", name, c.State, c.Status))
	}

	sendDiscordAlert(cfg, []Embed{{
		Title:       "Container Alert",
		Description: "Failing containers detected:\n" + strings.Join(lines, "\n"),
		Color:       16711680,
		Footer:      map[string]string{"text": fmt.Sprintf("Server: %s", cfg.ServerName)},
	}})
}

// ─── Main ────────────────────────────────────────────────────────

func main() {
	cfg := loadConfig()
	log.Printf("[INFO] Chowkidar started (interval=%s, threshold=%.0f%%, retries=%d)", cfg.MonitorInterval, cfg.Threshold, cfg.MaxRetries)

	// Prime CPU readings
	getSystemMetrics()
	getSelfMetrics()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	ticker := time.NewTicker(cfg.MonitorInterval)
	defer ticker.Stop()

	// Run once immediately
	runOnce(cfg)

	for {
		select {
		case <-ticker.C:
			runOnce(cfg)
		case sig := <-sigCh:
			log.Printf("[INFO] Received signal %v — shutting down", sig)
			return
		}
	}
}

func runOnce(cfg Config) {
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[ERROR] System check panic: %v", r)
			}
		}()
		runSystemCheck(cfg)
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[ERROR] Endpoint check panic: %v", r)
			}
		}()
		runEndpointChecks(cfg)
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[ERROR] Container check panic: %v", r)
			}
		}()
		runContainerChecks(cfg)
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[ERROR] Self metrics panic: %v", r)
			}
		}()
		self := getSelfMetrics()
		log.Printf("[INFO] Chowkidar self — CPU: %.1f%% | RAM: %.1f MB", self.CPUPct, self.RSS_MB)
	}()
}
