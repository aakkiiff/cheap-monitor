package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

type Config struct {
	DiscordWebhook        string
	ServerName            string
	Threshold             float64
	MonitorInterval       time.Duration
	RequestTimeout        time.Duration
	EndpointURLs          []string
	MaxRetries            int
	LogPort               int
	DataDir               string
	StatsRetentionDays    int
	StatsGranularitySecs  int
}

func loadConfig() Config {
	c := Config{
		DiscordWebhook:       getEnv("DISCORD_WEBHOOK_URL", ""),
		ServerName:           getEnv("SERVER_NAME", "Unknown"),
		Threshold:            getEnvFloat("THRESHOLD", 80),
		MonitorInterval:      time.Duration(getEnvInt("MONITOR_INTERVAL", 60)) * time.Second,
		RequestTimeout:       time.Duration(getEnvInt("REQUEST_TIMEOUT", 5)) * time.Second,
		MaxRetries:           getEnvInt("MAX_RETRIES", 3),
		LogPort:              getEnvInt("LOG_PORT", 8080),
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
