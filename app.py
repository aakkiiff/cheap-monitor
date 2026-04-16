import os
import json
import time
import signal
import random
import socket
import logging
import urllib.request
import urllib.error

import docker
import psutil

# --- Configuration ---
DISCORD_WEBHOOK_URL = os.getenv("DISCORD_WEBHOOK_URL", "")
THRESHOLD = float(os.getenv("THRESHOLD", "80"))
MONITOR_INTERVAL = int(os.getenv("MONITOR_INTERVAL", "60"))
SERVER_NAME = os.getenv("SERVER_NAME", "Unknown")
REQUEST_TIMEOUT = int(os.getenv("REQUEST_TIMEOUT", "5"))
MAX_RETRIES = int(os.getenv("MAX_RETRIES", "3"))
_raw_urls = [url.strip() for url in os.getenv("ENDPOINT_URLS", "").split(",") if url.strip()]
ENDPOINT_URLS = [u if u.startswith(("http://", "https://")) else f"https://{u}" for u in _raw_urls]

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
)
logger = logging.getLogger(__name__)

_shutting_down = False


def _handle_signal(signum, _frame):
    global _shutting_down
    logger.info("Received signal %s — shutting down gracefully", signum)
    _shutting_down = True


signal.signal(signal.SIGTERM, _handle_signal)
signal.signal(signal.SIGINT, _handle_signal)


# ─── Retry Utility ────────────────────────────────────────────────

def retry(fn, max_attempts=None, base_delay=1.0):
    """Call fn() with exponential backoff + jitter. Returns result or None."""
    max_attempts = max_attempts or MAX_RETRIES
    for attempt in range(1, max_attempts + 1):
        try:
            return fn()
        except Exception as e:
            if attempt == max_attempts:
                logger.error("%s failed after %d attempts: %s", fn.__name__, attempt, e)
                return None
            delay = min(base_delay * (2 ** (attempt - 1)), 30) + random.uniform(0, 0.5)
            logger.warning(
                "%s attempt %d/%d failed (%s) — retrying in %.1fs",
                fn.__name__, attempt, max_attempts, type(e).__name__, delay,
            )
            time.sleep(delay)


# ─── Discord Alerts ───────────────────────────────────────────────

def send_discord_alert(embeds):
    if not DISCORD_WEBHOOK_URL:
        logger.warning("DISCORD_WEBHOOK_URL not set — skipping alert")
        return

    def _post():
        payload = json.dumps({"embeds": embeds}).encode()
        req = urllib.request.Request(
            DISCORD_WEBHOOK_URL,
            data=payload,
            headers={"Content-Type": "application/json", "User-Agent": "SysMonitor/1.0"},
            method="POST",
        )
        return urllib.request.urlopen(req, timeout=REQUEST_TIMEOUT)

    result = retry(_post)
    if result is not None:
        logger.info("Discord alert sent")
    else:
        logger.error("Discord alert failed after all retries")


# ─── System Metrics ───────────────────────────────────────────────

def get_metrics():
    cpu = psutil.cpu_percent(interval=None)
    ram = psutil.virtual_memory().percent
    storage = psutil.disk_usage("/").percent
    return {"cpu": cpu, "ram": ram, "storage": storage}


# ─── Endpoint Checker ────────────────────────────────────────────

def _check_one_endpoint(url):
    start = time.monotonic()
    try:
        req = urllib.request.Request(url, method="GET")
        resp = urllib.request.urlopen(req, timeout=REQUEST_TIMEOUT)
        latency = (time.monotonic() - start) * 1000
        code = resp.status
        return {
            "url": url, "healthy": 200 <= code < 300,
            "code": code, "latency_ms": round(latency, 1), "error": None,
        }
    except urllib.error.HTTPError as e:
        latency = (time.monotonic() - start) * 1000
        return {
            "url": url, "healthy": False,
            "code": e.code, "latency_ms": round(latency, 1), "error": f"HTTP {e.code}",
        }
    except urllib.error.URLError as e:
        latency = (time.monotonic() - start) * 1000
        kind = "dns" if isinstance(e.reason, socket.gaierror) else "network"
        return {
            "url": url, "healthy": False,
            "code": None, "latency_ms": round(latency, 1), "error": f"{kind}: {e.reason}",
        }
    except Exception as e:
        latency = (time.monotonic() - start) * 1000
        return {
            "url": url, "healthy": False,
            "code": None, "latency_ms": round(latency, 1), "error": f"{type(e).__name__}: {e}",
        }


def check_endpoints():
    results = []
    for url in ENDPOINT_URLS:
        result = retry(lambda u=url: _check_one_endpoint(u), max_attempts=MAX_RETRIES)
        if result is None:
            result = {"url": url, "healthy": False, "code": None, "latency_ms": None, "error": "max retries exceeded"}
        results.append(result)
    return results


# ─── Docker Container Checker ─────────────────────────────────────

def _create_docker_client():
    try:
        client = docker.from_env()
        client.ping()
        return client
    except Exception:
        return None


docker_client = _create_docker_client()


def _docker_ping(client):
    try:
        client.ping()
        return True
    except Exception:
        return False


def check_containers():
    global docker_client
    bad = []

    if docker_client is None or not _docker_ping(docker_client):
        logger.warning("Docker client stale — reconnecting")
        docker_client = _create_docker_client()
        if docker_client is None:
            logger.error("Cannot connect to Docker daemon")
            return bad

    try:
        containers = docker_client.containers.list(all=True)
    except Exception as e:
        logger.error("Failed to list containers: %s", e)
        docker_client = _create_docker_client()
        return bad

    for container in containers:
        status = container.status
        health = container.attrs.get("State", {}).get("Health", {}).get("Status") or "n/a"
        if status in ("exited", "dead", "removing") or health == "unhealthy":
            bad.append({"name": container.name, "status": status, "health": health})

    return bad


# ─── Subsystem Runners (isolated) ─────────────────────────────────

def run_system_check():
    metrics = get_metrics()
    logger.info(
        "CPU: %.1f%% | RAM: %.1f%% | Storage: %.1f%%",
        metrics["cpu"], metrics["ram"], metrics["storage"],
    )
    exceeded = [k for k, v in metrics.items() if v >= THRESHOLD]
    if not exceeded:
        return
    send_discord_alert([{
        "title": "System Resource Alert",
        "description": (
            f"Threshold exceeded ({THRESHOLD:.0f}%)\n"
            f"**CPU:** {metrics['cpu']:.1f}%\n"
            f"**RAM:** {metrics['ram']:.1f}%\n"
            f"**Storage:** {metrics['storage']:.1f}%"
        ),
        "color": 16711680,
        "footer": {"text": f"Server: {SERVER_NAME}"},
    }])


def run_endpoint_checks():
    if not ENDPOINT_URLS:
        return

    results = check_endpoints()
    for r in results:
        logger.info(
            "Endpoint %s — %s (code=%s latency=%.1fms error=%s)",
            r["url"], "healthy" if r["healthy"] else "unhealthy",
            r["code"], r["latency_ms"] or 0, r["error"],
        )

    unhealthy = [r for r in results if not r["healthy"]]
    if not unhealthy:
        return

    lines = "\n".join(
        f"- **{r['url']}** — {r['error'] or r['code']} ({r['latency_ms']}ms)"
        for r in unhealthy
    )
    send_discord_alert([{
        "title": "Endpoint Alert",
        "description": f"The following endpoints are unhealthy:\n{lines}",
        "color": 16711680,
        "footer": {"text": f"Server: {SERVER_NAME}"},
    }])


def run_container_checks():
    bad = check_containers()
    for c in bad:
        logger.info("Container %s — %s (health: %s)", c["name"], c["status"], c["health"])

    if not bad:
        return

    lines = "\n".join(
        f"- **{c['name']}** — status: {c['status']}, health: {c['health']}"
        for c in bad
    )
    send_discord_alert([{
        "title": "Container Alert",
        "description": f"Failing containers detected:\n{lines}",
        "color": 16711680,
        "footer": {"text": f"Server: {SERVER_NAME}"},
    }])


# ─── Main Monitor Loop ────────────────────────────────────────────

def monitor_loop():
    psutil.cpu_percent(interval=None)  # prime

    while not _shutting_down:
        try:
            run_system_check()
        except Exception:
            logger.exception("System metrics check failed")

        try:
            run_endpoint_checks()
        except Exception:
            logger.exception("Endpoint checks failed")

        try:
            run_container_checks()
        except Exception:
            logger.exception("Container checks failed")

        # Sleep in 1s increments for responsive shutdown
        for _ in range(MONITOR_INTERVAL):
            if _shutting_down:
                break
            time.sleep(1)

    logger.info("Monitor loop exited cleanly")


if __name__ == "__main__":
    logger.info(
        "Monitor started (interval=%ds, threshold=%.0f%%, retries=%d)",
        MONITOR_INTERVAL, THRESHOLD, MAX_RETRIES,
    )
    monitor_loop()
