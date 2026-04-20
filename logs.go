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

	_ "embed"
)

//go:embed dashboard.html
var dashboardHTML []byte

// ─── Container Info (for API response) ──────────────────────────

type containerInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Status string `json:"status"`
}

// ─── Docker Log Parsing ─────────────────────────────────────────

// Docker's multiplexed stream format: 8-byte header per frame
// [1 byte stream type] [3 bytes padding] [4 bytes payload size (big-endian)]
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

// ─── Log Server ─────────────────────────────────────────────────

func startLogServer(port int) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/containers", handleAPIContainers)
	mux.HandleFunc("GET /api/containers/{id}/logs", handleAPILogs)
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
