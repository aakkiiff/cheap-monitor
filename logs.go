package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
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

//go:embed uplot.min.js
var uplotJS []byte

//go:embed uplot.min.css
var uplotCSS []byte

// ─── Container Info (for API response) ──────────────────────────

type containerInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Status string `json:"status"`
}

// ─── Docker Log Streaming ───────────────────────────────────────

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

// ─── Stats Cache ────────────────────────────────────────────────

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

// ─── Stats History (JSONL file persistence) ─────────────────────

// statsHistoryPoint is one minute-aggregated snapshot written to JSONL.
type statsHistoryPoint struct {
	Timestamp int64                       `json:"ts"`
	Stats     []containerStatsAvg         `json:"stats"`
}

// containerStatsAvg holds averaged values over a 1-minute window.
type containerStatsAvg struct {
	Name     string  `json:"name"`
	CPUMilli int     `json:"cpu"`
	MemMB    float64 `json:"mem"`
}

// statsAccumulator collects 3-second samples and averages them per minute.
type statsAccumulator struct {
	mu           sync.Mutex
	samples      []map[string]containerStatsAvg
	tick         int
	ticksPerFlush int
	dataDir      string
}

var statsAcc *statsAccumulator

var serverConfig struct {
	DataDir        string
	RetentionDays  int
	GranularitySec int
}

func newStatsAccumulator(dataDir string, ticksPerFlush int) *statsAccumulator {
	return &statsAccumulator{
		dataDir:       dataDir,
		ticksPerFlush: ticksPerFlush,
	}
}

func (a *statsAccumulator) add(snapshot []containerStats) {
	a.mu.Lock()
	defer a.mu.Unlock()

	m := make(map[string]containerStatsAvg, len(snapshot))
	for _, s := range snapshot {
		m[s.Name] = containerStatsAvg{Name: s.Name, CPUMilli: s.CPUMilli, MemMB: s.MemMB}
	}
	a.samples = append(a.samples, m)
	a.tick++

	if a.tick >= a.ticksPerFlush {
		a.flush()
	}
}

func (a *statsAccumulator) flush() {
	// Average all samples per container
	merged := make(map[string][]containerStatsAvg)
	for _, m := range a.samples {
		for name, s := range m {
			merged[name] = append(merged[name], s)
		}
	}

	averages := make([]containerStatsAvg, 0, len(merged))
	for name, samples := range merged {
		var cpuSum int
		var memSum float64
		for _, s := range samples {
			cpuSum += s.CPUMilli
			memSum += s.MemMB
		}
		averages = append(averages, containerStatsAvg{
			Name:     name,
			CPUMilli: cpuSum / len(samples),
			MemMB:    memSum / float64(len(samples)),
		})
	}

	point := statsHistoryPoint{
		Timestamp: time.Now().Unix(),
		Stats:     averages,
	}

	a.writeToFile(point)
	a.samples = nil
	a.tick = 0
}

func (a *statsAccumulator) writeToFile(point statsHistoryPoint) {
	dir := filepath.Join(a.dataDir, "stats")
	os.MkdirAll(dir, 0755)

	filename := filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")

	line, err := json.Marshal(point)
	if err != nil {
		slog.Error("stats history marshal failed", "error", err)
		return
	}

	f, err := os.OpenFile(filename, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		slog.Error("stats history file open failed", "error", err)
		return
	}
	defer f.Close()

	f.Write(line)
	f.Write([]byte("\n"))
}

func rotateStatsFiles(dataDir string, retentionDays int) {
	dir := filepath.Join(dataDir, "stats")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			path := filepath.Join(dir, e.Name())
			os.Remove(path)
			slog.Info("rotated stats file", "file", e.Name())
		}
	}
}

// ─── Stats History API ──────────────────────────────────────────

type historyResponse struct {
	Timestamps []int64   `json:"ts"`
	CPU        []int     `json:"cpu"`
	Mem        []float64 `json:"mem"`
}

func handleAPIStatsHistory(w http.ResponseWriter, r *http.Request) {
	container := r.URL.Query().Get("container")
	if container == "" {
		http.Error(w, "missing container param", http.StatusBadRequest)
		return
	}

	hours := 1
	if h := r.URL.Query().Get("hours"); h != "" {
		if v, err := strconv.Atoi(h); err == nil && v > 0 && v <= 168 {
			hours = v
		}
	}

	dir := filepath.Join(serverConfig.DataDir, "stats")

	cutoff := time.Now().Add(-time.Duration(hours) * time.Hour)
	result := historyResponse{
		Timestamps: make([]int64, 0),
		CPU:        make([]int, 0),
		Mem:        make([]float64, 0),
	}

	// Determine which date files we need
	files := neededDateFiles(cutoff, time.Now())
	for _, fname := range files {
		path := filepath.Join(dir, fname)
		readHistoryFile(path, container, cutoff, &result)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func neededDateFiles(from, to time.Time) []string {
	var files []string
	d := from.Truncate(24 * time.Hour)
	for !d.After(to) {
		files = append(files, d.Format("2006-01-02")+".jsonl")
		d = d.AddDate(0, 0, 1)
	}
	return files
}

func readHistoryFile(path, container string, cutoff time.Time, result *historyResponse) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 64*1024)

	for scanner.Scan() {
		var point statsHistoryPoint
		if err := json.Unmarshal(scanner.Bytes(), &point); err != nil {
			continue
		}
		if time.Unix(point.Timestamp, 0).Before(cutoff) {
			continue
		}
		for _, s := range point.Stats {
			if s.Name == container {
				result.Timestamps = append(result.Timestamps, point.Timestamp)
				result.CPU = append(result.CPU, s.CPUMilli)
				result.Mem = append(result.Mem, s.MemMB)
				break
			}
		}
	}
}

func handleUPlotJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Write(uplotJS)
}

func handleUPlotCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(uplotCSS)
}

// ─── Stats Collector (background) ──────────────────────────────

func startStatsCollector(dataDir string, retentionDays, granularitySec int) {
	ticksPerFlush := 60 / granularitySec
	if ticksPerFlush < 1 {
		ticksPerFlush = 1
	}
	statsAcc = newStatsAccumulator(dataDir, ticksPerFlush)

	go func() {
		collectStats()
		ticker := time.NewTicker(time.Duration(granularitySec) * time.Second)
		defer ticker.Stop()

		rotateTick := 0
		for range ticker.C {
			collectStats()

			statsMu.RLock()
			snapshot := statsCache
			statsMu.RUnlock()

			statsAcc.add(snapshot)

			rotateTick++
			if rotateTick >= ticksPerFlush {
				rotateStatsFiles(dataDir, retentionDays)
				rotateTick = 0
			}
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

func startLogServer(port int, dataDir string, retentionDays, granularitySec int) *http.Server {
	serverConfig.DataDir = dataDir
	serverConfig.RetentionDays = retentionDays
	serverConfig.GranularitySec = granularitySec
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/containers", handleAPIContainers)
	mux.HandleFunc("GET /api/containers/{id}/logs", handleAPILogs)
	mux.HandleFunc("GET /api/stats", handleAPIStats)
	mux.HandleFunc("GET /api/stats/history", handleAPIStatsHistory)
	mux.HandleFunc("GET /assets/uplot.js", handleUPlotJS)
	mux.HandleFunc("GET /assets/uplot.css", handleUPlotCSS)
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
		startStatsCollector(dataDir, retentionDays, granularitySec)
		slog.Info("log dashboard started", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("log server error", "error", err)
		}
	}()

	return srv
}
