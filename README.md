# Chowkidar

Monitors system resources, HTTP endpoints, and Docker containers. Sends Discord alerts only on failures.

## Setup

```bash
docker compose up -d 
```

## Environment Variables

| Variable | Default | Description |
|---|---|---|
| `DISCORD_WEBHOOK_URL` | | Discord webhook for alerts |
| `SERVER_NAME` | `Unknown` | Name shown in alert footers |
| `THRESHOLD` | `80` | Resource % that triggers alert |
| `MONITOR_INTERVAL` | `60` | Seconds between checks |
| `ENDPOINT_URLS` | | Comma-separated URLs to monitor |


## What It Does

- **System** — checks CPU, RAM, disk usage. Alerts when above threshold.
- **Endpoints** — checks URLs for `2xx` response. Measures latency. Retries on failure.
- **Containers** — detects `exited`, `dead`, `removing`, and `unhealthy` containers via Docker socket.

Each subsystem is isolated. One failing doesn't stop the others. All external calls use exponential backoff retries. Handles `SIGTERM` for clean shutdown.
### On average, the monitor itself uses:
```
CPU: ~0.1%
RAM: ~35–40 MB
```