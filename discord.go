package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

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
			return err
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests {
			after := resp.Header.Get("Retry-After")
			if ms, e := strconv.Atoi(after); e == nil && ms > 0 {
				slog.Warn("Discord rate limited, waiting", "retry_after_ms", ms)
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
			return fmt.Errorf("rate limited")
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			slog.Error("Discord rejected request (will not retry)", "status", resp.StatusCode)
			return nil
		}

		if resp.StatusCode >= 500 {
			return fmt.Errorf("Discord server error: HTTP %d", resp.StatusCode)
		}

		return nil
	}, cfg.MaxRetries, 1*time.Second)

	if err != nil {
		slog.Error("Discord alert failed", "error", err)
	} else {
		slog.Info("Discord alert sent")
	}
}
