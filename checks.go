package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/mem"
	"github.com/shirou/gopsutil/v3/process"
)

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
		return r, err
	}
	defer resp.Body.Close()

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
