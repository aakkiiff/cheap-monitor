package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/mem"
	"github.com/shirou/gopsutil/v3/process"
)

// ─── Shared HTTP Clients (created once, reused) ──────────────────

var (
	defaultHTTPClient *http.Client
	dockerHTTPClient  *http.Client
)

func initHTTPClients(timeout time.Duration) {
	defaultHTTPClient = &http.Client{Timeout: timeout}

	socketPath := getEnv("DOCKER_SOCKET_PATH", "/var/run/docker.sock")
	dockerHTTPClient = &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", socketPath)
			},
		},
	}
}

// ─── Configuration ───────────────────────────────────────────────

type Config struct {
	DiscordWebhook  string
	ServerName      string
	Threshold       float64
	MonitorInterval time.Duration
	RequestTimeout  time.Duration
	EndpointURLs    []string
	MaxRetries      int
	LogPort              int
	DataDir              string
	StatsRetentionDays   int
	StatsGranularitySecs int
}

func loadConfig() Config {
	c := Config{
		DiscordWebhook:  getEnv("DISCORD_WEBHOOK_URL", ""),
		ServerName:      getEnv("SERVER_NAME", "Unknown"),
		Threshold:       getEnvFloat("THRESHOLD", 80),
		MonitorInterval: time.Duration(getEnvInt("MONITOR_INTERVAL", 60)) * time.Second,
		RequestTimeout:  time.Duration(getEnvInt("REQUEST_TIMEOUT", 5)) * time.Second,
		MaxRetries:      getEnvInt("MAX_RETRIES", 3),
		LogPort:         getEnvInt("LOG_PORT", 8080),
		DataDir:              getEnv("DATA_DIR", "/data"),
		StatsRetentionDays:   getEnvInt("STATS_RETENTION_DAYS", 7),
		StatsGranularitySecs: getEnvInt("STATS_GRANULARITY", 3),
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

func retry(name string, fn func() error, maxAttempts int, baseDelay time.Duration) error {
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := fn(); err != nil {
			lastErr = err
			if attempt == maxAttempts {
				slog.Error("failed after retries", "fn", name, "attempts", attempt, "error", err)
				return lastErr
			}
			delay := time.Duration(float64(baseDelay)*math.Pow(2, float64(attempt-1))) + time.Duration(rand.Float64()*500)*time.Millisecond
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
			slog.Warn("attempt failed, retrying", "fn", name, "attempt", fmt.Sprintf("%d/%d", attempt, maxAttempts), "error", err, "retry_in", delay)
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
	Timestamp   string            `json:"timestamp,omitempty"`
}

func sendDiscordAlert(cfg Config, embeds []Embed) {
	if cfg.DiscordWebhook == "" {
		slog.Warn("DISCORD_WEBHOOK_URL not set — skipping alert")
		return
	}

	payload, _ := json.Marshal(map[string][]Embed{"embeds": embeds})

	err := retry("discord_webhook", func() error {
		req, _ := http.NewRequest("POST", cfg.DiscordWebhook, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Chowkidar/1.0")

		resp, err := defaultHTTPClient.Do(req)
		if err != nil {
			return err // network error — retry
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests {
			// Honor Discord's Retry-After header
			after := resp.Header.Get("Retry-After")
			if ms, e := strconv.Atoi(after); e == nil && ms > 0 {
				slog.Warn("Discord rate limited, waiting", "retry_after_ms", ms)
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
			return fmt.Errorf("rate limited")
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			// 4xx — permanent client error (bad webhook, unauthorized, etc.). Do NOT retry.
			slog.Error("Discord rejected request (will not retry)", "status", resp.StatusCode)
			return nil // return nil so retry loop stops
		}

		if resp.StatusCode >= 500 {
			return fmt.Errorf("Discord server error: HTTP %d", resp.StatusCode) // server error — retry
		}

		return nil
	}, cfg.MaxRetries, 1*time.Second)

	if err != nil {
		slog.Error("Discord alert failed", "error", err)
	} else {
		slog.Info("Discord alert sent")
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
	slog.Info("system metrics", "cpu", fmt.Sprintf("%.1f%%", metrics.CPU), "ram", fmt.Sprintf("%.1f%%", metrics.RAM), "storage", fmt.Sprintf("%.1f%%", metrics.Storage))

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
		Color:     16711680,
		Footer:    map[string]string{"text": fmt.Sprintf("Server: %s", cfg.ServerName)},
		Timestamp: time.Now().Format(time.RFC3339),
	}})
}

// ─── Endpoint Checker ────────────────────────────────────────────

type EndpointResult struct {
	URL        string
	Healthy    bool
	StatusCode int
	LatencyMs  float64
	Error      string
}

func checkOneEndpoint(targetURL string, timeout time.Duration) (EndpointResult, error) {
	start := time.Now()

	c := &http.Client{Timeout: timeout}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}

	req, err := http.NewRequest("GET", targetURL, nil)
	if err != nil {
		latency := time.Since(start).Seconds() * 1000
		r := EndpointResult{URL: targetURL, LatencyMs: latency, Error: fmt.Sprintf("invalid url: %s", err)}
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
		r := EndpointResult{URL: targetURL, LatencyMs: latency, Error: errStr}
		return r, err // network error — retry
	}
	defer resp.Body.Close()

	// Got an HTTP response — classify and return, never retry.
	healthy := resp.StatusCode >= 200 && resp.StatusCode < 400
	var errStr string
	if !healthy {
		errStr = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return EndpointResult{URL: targetURL, Healthy: healthy, StatusCode: resp.StatusCode, LatencyMs: latency, Error: errStr}, nil
}

func runEndpointChecks(cfg Config) {
	if len(cfg.EndpointURLs) == 0 {
		return
	}

	var results []EndpointResult
	for _, u := range cfg.EndpointURLs {
		var result EndpointResult

		err := retry("endpoint:"+u, func() error {
			var reqErr error
			result, reqErr = checkOneEndpoint(u, cfg.RequestTimeout)
			return reqErr
		}, cfg.MaxRetries, 1*time.Second)

		if err != nil {
			result.Healthy = false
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
		slog.Info("endpoint check", "url", r.URL, "status", status, "code", r.StatusCode, "latency_ms", fmt.Sprintf("%.1f", r.LatencyMs), "error", r.Error)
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
		Timestamp:   time.Now().Format(time.RFC3339),
	}})
}

// ─── Docker Container Checker (raw HTTP over unix socket) ─────────

type dockerContainer struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	State  string   `json:"State"`
	Status string   `json:"Status"`
}

func checkContainers() ([]dockerContainer, error) {
	resp, err := dockerHTTPClient.Get("http://localhost/containers/json?all=true")
	if err != nil {
		return nil, fmt.Errorf("docker api: %s", err)
	}
	defer resp.Body.Close()

	var all []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&all); err != nil {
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
		slog.Error("container check failed", "error", err)
		return
	}

	for _, c := range bad {
		name := strings.TrimPrefix(c.Names[0], "/")
		slog.Info("unhealthy container", "name", name, "state", c.State)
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
		Timestamp:   time.Now().Format(time.RFC3339),
	}})
}

// ─── Main ────────────────────────────────────────────────────────

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	cfg := loadConfig()
	initHTTPClients(cfg.RequestTimeout)

	slog.Info("Chowkidar started", "interval", cfg.MonitorInterval, "threshold", fmt.Sprintf("%.0f%%", cfg.Threshold), "retries", cfg.MaxRetries, "log_port", cfg.LogPort)

	// Prime CPU readings
	getSystemMetrics()
	getSelfMetrics()

	// Start log dashboard
	var logSrv *http.Server
	if cfg.LogPort > 0 {
		logSrv = startLogServer(cfg.LogPort, cfg.DataDir, cfg.StatsRetentionDays, cfg.StatsGranularitySecs)
	}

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
			slog.Info("shutting down", "signal", sig)
			if logSrv != nil {
				shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
				logSrv.Shutdown(shutCtx)
				shutCancel()
			}
			return
		}
	}
}

func runOnce(cfg Config) {
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("system check panic", "panic", r)
			}
		}()
		runSystemCheck(cfg)
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("endpoint check panic", "panic", r)
			}
		}()
		runEndpointChecks(cfg)
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("container check panic", "panic", r)
			}
		}()
		runContainerChecks(cfg)
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("self metrics panic", "panic", r)
			}
		}()
		self := getSelfMetrics()
		slog.Info("chowkidar self", "cpu", fmt.Sprintf("%.1f%%", self.CPUPct), "ram", fmt.Sprintf("%.1f MB", self.RSS_MB))
	}()
}
