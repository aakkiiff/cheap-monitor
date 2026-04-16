import os
import json
import time
import logging
import urllib.request
import urllib.error

import docker
import psutil

DISCORD_WEBHOOK_URL = os.getenv("DISCORD_WEBHOOK_URL", "")
THRESHOLD = float(os.getenv("THRESHOLD", "80"))
MONITOR_INTERVAL = int(os.getenv("MONITOR_INTERVAL", "60"))
SERVER_NAME = os.getenv("SERVER_NAME", "Unknown")
_raw_urls = [url.strip() for url in os.getenv("ENDPOINT_URLS", "").split(",") if url.strip()]
ENDPOINT_URLS = [u if u.startswith(("http://", "https://")) else f"https://{u}" for u in _raw_urls]

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
)
logger = logging.getLogger(__name__)

docker_client = docker.from_env()


def send_discord_alert(embeds):
    if not DISCORD_WEBHOOK_URL:
        logger.warning("DISCORD_WEBHOOK_URL not set — skipping alert")
        return
    payload = json.dumps({"embeds": embeds}).encode()
    req = urllib.request.Request(
        DISCORD_WEBHOOK_URL,
        data=payload,
        headers={"Content-Type": "application/json", "User-Agent": "SysMonitor/1.0"},
        method="POST",
    )
    try:
        urllib.request.urlopen(req, timeout=5)
        logger.info("Discord alert sent")
    except (urllib.error.URLError, OSError) as e:
        logger.error("Failed to send Discord alert: %s", e)


def get_metrics():
    cpu = psutil.cpu_percent(interval=None)
    ram = psutil.virtual_memory().percent
    storage = psutil.disk_usage("/").percent
    return {"cpu": cpu, "ram": ram, "storage": storage}


def check_endpoints():
    results = {}
    for url in ENDPOINT_URLS:
        try:
            req = urllib.request.Request(url, method="GET")
            resp = urllib.request.urlopen(req, timeout=5)
            healthy = resp.status == 200
        except (urllib.error.URLError, OSError):
            healthy = False
        results[url] = "healthy" if healthy else "unhealthy"
    return results


def check_containers():
    bad = []
    try:
        # list(all=True) includes stopped/exited containers too
        for container in docker_client.containers.list(all=True):
            status = container.status
            attrs = container.attrs
            health = attrs.get("State", {}).get("Health", {}).get("Status") or "n/a"
            if status in ("exited", "dead", "removing") or health == "unhealthy":
                bad.append({"name": container.name, "status": status, "health": health})
    except Exception as e:
        logger.error("Failed to check containers: %s", e)
    return bad


def monitor_loop():
    psutil.cpu_percent(interval=None)

    while True:
        # --- System metrics ---
        metrics = get_metrics()
        logger.info(
            "CPU: %.1f%% | RAM: %.1f%% | Storage: %.1f%%",
            metrics["cpu"], metrics["ram"], metrics["storage"],
        )

        exceeded = [k for k, v in metrics.items() if v >= THRESHOLD]
        if exceeded:
            field_lines = (
                f"**CPU:** {metrics['cpu']:.1f}%\n"
                f"**RAM:** {metrics['ram']:.1f}%\n"
                f"**Storage:** {metrics['storage']:.1f}%"
            )
            send_discord_alert([{
                "title": "System Resource Alert",
                "description": f"Threshold exceeded ({THRESHOLD:.0f}%)\n{field_lines}",
                "color": 16711680,
                "footer": {"text": f"Server: {SERVER_NAME}"},
            }])

        # --- Endpoint checks ---
        endpoints = check_endpoints() if ENDPOINT_URLS else {}
        for url, status in endpoints.items():
            logger.info("Endpoint %s — %s", url, status)

        unhealthy_eps = [url for url, s in endpoints.items() if s == "unhealthy"]
        if unhealthy_eps:
            send_discord_alert([{
                "title": "Endpoint Alert",
                "description": "The following endpoints are unhealthy:\n"
                               + "\n".join(f"- {url}" for url in unhealthy_eps),
                "color": 16711680,
                "footer": {"text": f"Server: {SERVER_NAME}"},
            }])

        # --- Container checks ---
        unhealthy_ctrs = check_containers()
        for c in unhealthy_ctrs:
            logger.info("Container %s — %s (%s)", c["name"], c["status"], c["health"])

        if unhealthy_ctrs:
            ctr_lines = "\n".join(
                f"- **{c['name']}** — status: {c['status']}, health: {c['health']}"
                for c in unhealthy_ctrs
            )
            send_discord_alert([{
                "title": "Container Alert",
                "description": f"Unhealthy containers detected:\n{ctr_lines}",
                "color": 16711680,
                "footer": {"text": f"Server: {SERVER_NAME}"},
            }])

        time.sleep(MONITOR_INTERVAL)


if __name__ == "__main__":
    logger.info("Monitor started (interval=%ds, threshold=%.0f%%)", MONITOR_INTERVAL, THRESHOLD)
    monitor_loop()
