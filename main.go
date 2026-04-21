package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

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

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	cfg := loadConfig()
	initHTTPClients(cfg.RequestTimeout)

	slog.Info("Chowkidar started", "interval", cfg.MonitorInterval, "threshold", fmt.Sprintf("%.0f%%", cfg.Threshold), "retries", cfg.MaxRetries, "log_port", cfg.LogPort)

	getSystemMetrics()
	getSelfMetrics()

	var logSrv *http.Server
	if cfg.LogPort > 0 {
		logSrv = startLogServer(cfg.LogPort, cfg.DataDir, cfg.StatsRetentionDays, cfg.StatsGranularitySecs)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	ticker := time.NewTicker(cfg.MonitorInterval)
	defer ticker.Stop()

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
