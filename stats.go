package main

import (
	"database/sql"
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

	_ "modernc.org/sqlite"
)

const (
	sampleInterval = 5 * time.Second
	ticksPerFlush  = 6
)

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
			Stats struct {
				Cache uint64 `json:"cache"`
			} `json:"stats"`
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

	usedMem := raw.MemoryStats.Usage - raw.MemoryStats.Stats.Cache

	return containerStats{
		ID:         id[:12],
		Name:       strings.TrimPrefix(raw.Name, "/"),
		CPUMilli:   cpuMilli,
		MemMB:      float64(usedMem) / 1024 / 1024,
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

type containerStatsAvg struct {
	Name     string  `json:"name"`
	CPUMilli int     `json:"cpu"`
	MemMB    float64 `json:"mem"`
}

func initDB(dataDir string) *sql.DB {
	dir := filepath.Join(dataDir, "stats")
	os.MkdirAll(dir, 0755)

	dbPath := filepath.Join(dir, "stats.db")
	db, err := sql.Open("sqlite", dbPath+"?_journal_mode=WAL&_synchronous=NORMAL")
	if err != nil {
		slog.Error("sqlite open failed", "error", err)
		return nil
	}

	db.SetMaxOpenConns(1)

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS stats_history (
			ts        INTEGER NOT NULL,
			container TEXT    NOT NULL,
			cpu       INTEGER NOT NULL,
			mem       REAL    NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_stats_ts ON stats_history(ts);
		CREATE INDEX IF NOT EXISTS idx_stats_container_ts ON stats_history(container, ts);
	`)
	if err != nil {
		slog.Error("sqlite schema init failed", "error", err)
		return nil
	}

	return db
}

type statsAccumulator struct {
	mu      sync.Mutex
	samples []map[string]containerStatsAvg
	db      *sql.DB
}

var statsAcc *statsAccumulator

var statsDB *sql.DB

func newStatsAccumulator(db *sql.DB) *statsAccumulator {
	return &statsAccumulator{db: db}
}

func (a *statsAccumulator) add(snapshot []containerStats) {
	a.mu.Lock()
	m := make(map[string]containerStatsAvg, len(snapshot))
	for _, s := range snapshot {
		m[s.Name] = containerStatsAvg{Name: s.Name, CPUMilli: s.CPUMilli, MemMB: s.MemMB}
	}
	a.samples = append(a.samples, m)
	shouldFlush := len(a.samples) >= ticksPerFlush
	a.mu.Unlock()

	if shouldFlush {
		a.flush()
	}
}

func (a *statsAccumulator) flush() {
	a.mu.Lock()
	samples := a.samples
	a.samples = nil
	a.mu.Unlock()

	if len(samples) == 0 {
		return
	}

	merged := make(map[string][]containerStatsAvg)
	for _, m := range samples {
		for name, s := range m {
			merged[name] = append(merged[name], s)
		}
	}

	ts := time.Now().Unix()

	tx, err := a.db.Begin()
	if err != nil {
		slog.Error("sqlite begin failed", "error", err)
		return
	}

	stmt, err := tx.Prepare("INSERT INTO stats_history (ts, container, cpu, mem) VALUES (?, ?, ?, ?)")
	if err != nil {
		slog.Error("sqlite prepare failed", "error", err)
		tx.Rollback()
		return
	}

	for name, s := range merged {
		var cpuSum int
		var memSum float64
		for _, v := range s {
			cpuSum += v.CPUMilli
			memSum += v.MemMB
		}
		stmt.Exec(ts, name, cpuSum/len(s), memSum/float64(len(s)))
	}
	stmt.Close()

	if err := tx.Commit(); err != nil {
		slog.Error("sqlite commit failed", "error", err)
	}
}

func rotateStatsDB(db *sql.DB, retentionDays int) {
	cutoff := time.Now().AddDate(0, 0, -retentionDays).Unix()
	result, err := db.Exec("DELETE FROM stats_history WHERE ts < ?", cutoff)
	if err != nil {
		slog.Error("sqlite rotation failed", "error", err)
		return
	}
	if n, _ := result.RowsAffected(); n > 0 {
		slog.Info("rotated stats rows", "deleted", n)
	}
}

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

	var minutes int
	if m := r.URL.Query().Get("minutes"); m != "" {
		if v, err := strconv.Atoi(m); err == nil && v > 0 && v <= 10080 {
			minutes = v
		}
	}
	if minutes == 0 {
		hours := 1
		if h := r.URL.Query().Get("hours"); h != "" {
			if v, err := strconv.Atoi(h); err == nil && v > 0 && v <= 168 {
				hours = v
			}
		}
		minutes = hours * 60
	}

	cutoff := time.Now().Add(-time.Duration(minutes) * time.Minute).Unix()

	rows, err := statsDB.Query(
		"SELECT ts, cpu, mem FROM stats_history WHERE container = ? AND ts >= ? ORDER BY ts",
		container, cutoff,
	)
	if err != nil {
		slog.Error("sqlite history query failed", "error", err)
		http.Error(w, "failed to query history", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	result := historyResponse{
		Timestamps: make([]int64, 0),
		CPU:        make([]int, 0),
		Mem:        make([]float64, 0),
	}
	for rows.Next() {
		var ts int64
		var cpu int
		var mem float64
		if err := rows.Scan(&ts, &cpu, &mem); err != nil {
			continue
		}
		result.Timestamps = append(result.Timestamps, ts)
		result.CPU = append(result.CPU, cpu)
		result.Mem = append(result.Mem, mem)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func startStatsCollector(dataDir string, retentionDays int) {
	db := initDB(dataDir)
	if db == nil {
		slog.Error("failed to initialize stats database, history collection disabled")
		return
	}

	statsDB = db
	statsAcc = newStatsAccumulator(db)

	go func() {
		collectStats()
		ticker := time.NewTicker(sampleInterval)
		defer ticker.Stop()

		lastRotate := time.Now()
		for range ticker.C {
			collectStats()

			statsMu.RLock()
			snapshot := statsCache
			statsMu.RUnlock()

			statsAcc.add(snapshot)

			if time.Since(lastRotate) >= time.Hour {
				rotateStatsDB(db, retentionDays)
				lastRotate = time.Now()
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
