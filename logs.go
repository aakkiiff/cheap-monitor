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

// ─── Docker Log Parsing ─────────────────────────────────────────

func parseDockerLogs(r io.Reader) string {
	var out strings.Builder
	header := make([]byte, 8)
	for {
		if _, err := io.ReadFull(r, header); err != nil {
			break
		}
		size := binary.BigEndian.Uint32(header[4:8])
		if size == 0 {
			continue
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(r, payload); err != nil {
			break
		}
		out.Write(payload)
	}
	return out.String()
}

func fetchContainerLogs(containerID string, tail int) (string, error) {
	u := fmt.Sprintf("http://localhost/containers/%s/logs?stdout=true&stderr=true&tail=%d", containerID, tail)
	resp, err := dockerHTTPClient.Get(u)
	if err != nil {
		return "", fmt.Errorf("docker logs api: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("docker returned HTTP %d", resp.StatusCode)
	}

	return parseDockerLogs(io.LimitReader(resp.Body, 5*1024*1024)), nil
}

// ─── HTTP Handlers ──────────────────────────────────────────────

func handleAPIContainers(w http.ResponseWriter, r *http.Request) {
	resp, err := dockerHTTPClient.Get("http://localhost/containers/json?all=true")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	var raw []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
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

	logs, err := fetchContainerLogs(id, tail)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(logs))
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

func handleAPIStats(w http.ResponseWriter, r *http.Request) {
	resp, err := dockerHTTPClient.Get("http://localhost/containers/json")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	var containers []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&containers); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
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

	srv := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}

	go func() {
		slog.Info("log dashboard started", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("log server error", "error", err)
		}
	}()

	return srv
}
