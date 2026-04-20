package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "embed"
)

//go:embed dashboard.html
var dashboardHTML []byte

//go:embed stats.html
var statsHTML []byte

// ─── Container Info (for API response) ──────────────────────────

type containerInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Status string `json:"status"`
}

// ─── Docker Log Streaming ───────────────────────────────────────

// streamDockerLogs parses Docker's multiplexed stream and writes
// each frame's payload directly to dst. Uses a single reusable buffer.
func streamDockerLogs(dst io.Writer, src io.Reader) error {
	header := make([]byte, 8)
	buf := make([]byte, 32*1024)

	for {
		if _, err := io.ReadFull(src, header); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		size := binary.BigEndian.Uint32(header[4:8])
		if size == 0 {
			continue
		}
		if cap(buf) < int(size) {
			buf = make([]byte, size)
		}
		if _, err := io.ReadFull(src, buf[:size]); err != nil {
			return err
		}
		if _, err := dst.Write(buf[:size]); err != nil {
			return err
		}
	}
}

func dockerLogsURL(containerID string, tail int) string {
	return fmt.Sprintf("http://localhost/containers/%s/logs?stdout=true&stderr=true&tail=%d", containerID, tail)
}

// ─── HTTP Handlers ──────────────────────────────────────────────

func handleAPIContainers(w http.ResponseWriter, r *http.Request) {
	resp, err := dockerHTTPClient.Get("http://localhost/containers/json?all=true")
	if err != nil {
		slog.Error("containers api failed", "error", err)
		http.Error(w, "failed to list containers", http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	var raw []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		slog.Error("containers parse failed", "error", err)
		http.Error(w, "failed to parse containers", http.StatusInternalServerError)
		return
	}

	containers := make([]containerInfo, 0, len(raw))
	for _, c := range raw {
		name := c.ID[:12]
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		containers = append(containers, containerInfo{
			ID:     c.ID,
			Name:   name,
			State:  c.State,
			Status: c.Status,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(containers)
}

func handleAPILogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "missing container id", http.StatusBadRequest)
		return
	}

	tail := 1000
	if t := r.URL.Query().Get("tail"); t != "" {
		if v, err := strconv.Atoi(t); err == nil && v > 0 {
			tail = v
		}
	}

	resp, err := dockerHTTPClient.Get(dockerLogsURL(id, tail))
	if err != nil {
		slog.Error("logs api failed", "container", id, "error", err)
		http.Error(w, "failed to fetch logs", http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		slog.Error("logs api returned non-200", "container", id, "status", resp.StatusCode)
		http.Error(w, "failed to fetch logs", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	streamDockerLogs(w, io.LimitReader(resp.Body, 5*1024*1024))
}

func handleDashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(dashboardHTML)
}

// ─── Docker Stats ───────────────────────────────────────────────

type containerStats struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	CPUMilli   int     `json:"cpu_milli"`
	MemMB      float64 `json:"mem_mb"`
	MemLimitMB float64 `json:"mem_limit_mb"`
}

func fetchContainerStats(id string) (containerStats, error) {
	u := fmt.Sprintf("http://localhost/containers/%s/stats?stream=false", id)
	resp, err := dockerHTTPClient.Get(u)
	if err != nil {
		return containerStats{}, fmt.Errorf("docker stats: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return containerStats{}, fmt.Errorf("docker returned HTTP %d", resp.StatusCode)
	}

	var raw struct {
		Name string `json:"name"`
		CPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs     int    `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
		MemoryStats struct {
			Usage uint64 `json:"usage"`
			Limit uint64 `json:"limit"`
		} `json:"memory_stats"`
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&raw); err != nil {
		return containerStats{}, fmt.Errorf("parse stats: %w", err)
	}

	cpuDelta := float64(raw.CPUStats.CPUUsage.TotalUsage - raw.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(raw.CPUStats.SystemCPUUsage - raw.PreCPUStats.SystemCPUUsage)
	var cpuMilli int
	if sysDelta > 0 && raw.CPUStats.OnlineCPUs > 0 {
		cpuMilli = int((cpuDelta / sysDelta) * float64(raw.CPUStats.OnlineCPUs) * 1000)
	}

	return containerStats{
		ID:         id[:12],
		Name:       strings.TrimPrefix(raw.Name, "/"),
		CPUMilli:   cpuMilli,
		MemMB:      float64(raw.MemoryStats.Usage) / 1024 / 1024,
		MemLimitMB: float64(raw.MemoryStats.Limit) / 1024 / 1024,
	}, nil
}

var (
	statsCache     []containerStats
	statsCacheJSON []byte
	statsMu        sync.RWMutex
)

func collectStats() {
	resp, err := dockerHTTPClient.Get("http://localhost/containers/json")
	if err != nil {
		slog.Error("stats container list failed", "error", err)
		return
	}
	defer resp.Body.Close()

	var containers []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&containers); err != nil {
		slog.Error("stats container parse failed", "error", err)
		return
	}

	stats := make([]containerStats, 0, len(containers))
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, c := range containers {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			s, err := fetchContainerStats(id)
			if err != nil {
				return
			}
			mu.Lock()
			stats = append(stats, s)
			mu.Unlock()
		}(c.ID)
	}
	wg.Wait()

	encoded, err := json.Marshal(stats)
	if err != nil {
		return
	}

	statsMu.Lock()
	statsCache = stats
	statsCacheJSON = encoded
	statsMu.Unlock()
}

func startStatsCollector() {
	go func() {
		// Initial collection
		collectStats()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			collectStats()
		}
	}()
}

func handleAPIStats(w http.ResponseWriter, r *http.Request) {
	statsMu.RLock()
	data := statsCacheJSON
	statsMu.RUnlock()

	if data == nil {
		http.Error(w, "stats not ready yet", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func handleStatsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(statsHTML)
}

// ─── Log Server ─────────────────────────────────────────────────

func startLogServer(port int) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/containers", handleAPIContainers)
	mux.HandleFunc("GET /api/containers/{id}/logs", handleAPILogs)
	mux.HandleFunc("GET /api/stats", handleAPIStats)
	mux.HandleFunc("GET /stats", handleStatsPage)
	mux.HandleFunc("GET /", handleDashboard)

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		startStatsCollector()
		slog.Info("log dashboard started", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("log server error", "error", err)
		}
	}()

	return srv
}
