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
	"time"

	_ "embed"
)

//go:embed ui/dashboard.html
var dashboardHTML []byte

//go:embed ui/dashboard.css
var dashboardCSS []byte

//go:embed ui/dashboard.js
var dashboardJS []byte

//go:embed ui/stats.html
var statsHTML []byte

//go:embed ui/stats.css
var statsCSS []byte

//go:embed ui/stats.js
var statsJS []byte

//go:embed ui/uplot.min.js
var uplotJS []byte

//go:embed ui/uplot.min.css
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

func handleUPlotJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Write(uplotJS)
}

func handleUPlotCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(uplotCSS)
}

func handleDashboardCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(dashboardCSS)
}

func handleDashboardJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Write(dashboardJS)
}

func handleStatsCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(statsCSS)
}

func handleStatsJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Write(statsJS)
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
	mux.HandleFunc("GET /assets/dashboard.css", handleDashboardCSS)
	mux.HandleFunc("GET /assets/dashboard.js", handleDashboardJS)
	mux.HandleFunc("GET /assets/stats.css", handleStatsCSS)
	mux.HandleFunc("GET /assets/stats.js", handleStatsJS)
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
