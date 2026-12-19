# server-monitor

A lightweight, zero-dependency server resource monitoring and visualization dashboard built with the Go standard library and an embedded dark Web UI (vanilla HTML/CSS/Canvas). Designed for low-memory Linux VPS hosts.

## Features

- **Minimal Footprint**: Single static binary (~7 MB) with zero third-party Go modules and no external database. Typically uses ~9 MB RSS; recommended systemd limits are `MemoryMax=128M` / `CPUQuota=15%`.
- **Real-Time Streaming (2s)**: Pushes snapshots over Server-Sent Events (`/api/stream`) with automatic reconnect and polling fallback.
- **7-Day History Persistence**: In-memory 2s circular buffer (`15m` / `1h`) plus append-only 1m downsampled JSONL storage (`6h` / `24h` / `7d`) with hourly atomic compaction.
- **Comprehensive Metrics**:
  - CPU total, user/sys/iowait/steal breakdown, per-core bars, and load averages
  - Memory and Swap usage
  - Disk mountpoints, live read/write throughput & IOPS, and periodic background directory breakdown (`nice -n 19 du`, including `/opt/*` drill-down)
  - Network throughput on primary interfaces, per-interface counters, and TCP socket states (`ESTABLISHED`, `TIME_WAIT`, `LISTEN`)
  - Docker containers via `/var/run/docker.sock` (status, health, CPU, cgroup v2 memory, net/block I/O, port mappings)
  - Top processes table with CPU/memory sorting and live filtering
  - Systemd service status (configurable via `WATCHED_SERVICES`, plus dynamic discovery for `syncthing@*.service`)
- **Alerting**: In-UI alert banner for disk, memory, swap, CPU, unhealthy/exited containers, and inactive services, plus optional webhook notifications (Feishu/Lark, DingTalk, or generic JSON) with 15-minute cooldown.

## Project Structure

```text
.
├── main.go                          # Entrypoint, flags, env config, embedded web assets
├── internal/
│   ├── alert/
│   │   ├── email.go                 # Zero-dependency SMTP/MIME sender & HTML alert cards
│   │   ├── engine.go                # Stateful pre-failure alert engine (debounce/escalation/recovery)
│   │   └── notifier.go              # Optional Feishu / DingTalk / generic webhook notifier
│   ├── collector/                   # /proc, /sys, Docker socket, and systemd collectors
│   ├── server/http.go               # HTTP API, static file serving, and SSE streaming
│   └── storage/history.go           # Ring buffer + 7-day JSONL persistence & compaction
├── web/                             # Embedded dashboard (index.html, styles.css, app.js)
├── deploy/
│   ├── alert.env.example            # SMTP / threshold configuration template
│   ├── Caddyfile.example            # Reverse proxy + Basic Auth + unbuffered SSE example
│   ├── server-monitor.service.example
│   └── deploy.sh                    # Test, cross-compile, upload, and restart script
├── .github/workflows/ci.yml         # Format, vet, test, and static build workflow
└── Makefile
```

## Email Alerting & Pre-Failure Rules

The built-in stateful alert engine monitors impending failures with debounce, severity escalation (`warning` → `critical`), cooldown suppression, batching into one incident email, and recovery notifications (`[已恢复]`):

| Rule | Default Trigger | Sustained For | Severity |
|---|---|---|---|
| CPU usage | `>= 85%` / `>= 95%` | `60s` | warning / critical |
| Load average (5m) | `>= 2.0×` / `>= 3.0×` CPU cores | `60s` | warning / critical |
| Memory / OOM risk | `>= 85%` / `>= 92%` or `< 200 MiB` free | `30s` | warning / critical |
| Swap pressure | `>= 50%` / `>= 80%` | `60s` | warning / critical |
| Disk `/` space | `>= 85%` / `>= 92%` or `< 3 GiB` free | `30s` | warning / critical |
| Disk `/` inodes | `>= 85%` / `>= 95%` | `30s` | warning / critical |
| Disk fill forecast | `>= 75%` and projected full in `< 48h` | `60s` | warning |
| Docker container | `unhealthy` or newly exited non-zero | `30s` / `15s` | critical |
| Systemd service | watched unit not `active` | `20s` | critical |

Pre-existing exited containers observed on startup are baselined and ignored until restarted, avoiding noise from old stopped containers.

### Enable SMTP Email Alerts

Copy `deploy/alert.env.example` to `/opt/server-monitor/alert.env` (`chmod 600`), fill in your SMTP credentials (supports QQ Mail, 163 Mail, Gmail, Resend, or any standard SMTP server), and restart:

```bash
systemctl restart server-monitor
```

Then check status in the dashboard header or click **测试邮件** (`POST /api/alerts/test`).

## Authentication (API Key)

When `API_KEY` is configured (via env var or `/opt/server-monitor/alert.env`), all monitoring endpoints require authentication without using browser Basic Auth popups:

- **Web UI**: Opens directly to a dark API Key unlock screen (works in desktop browsers, mobile, and IDE webviews). Successful unlock issues a 30-day `HttpOnly` session cookie (`sm_session`). Failed attempts are rate-limited (10 failures / 5 minutes per IP → `429 Too Many Requests`).
- **Auto-unlock link**: `https://<YOUR_DOMAIN>/?key=<API_KEY>` (automatically logs in and strips `?key=` from the address bar).
- **Programmatic access**: Pass `X-API-Key: <API_KEY>`, `Authorization: Bearer <API_KEY>`, or `?key=<API_KEY>`.

## Configuration (Environment Variables)

| Variable | Default | Description |
|---|---|---|
| `LISTEN_ADDR` | `127.0.0.1:18087` | HTTP listen address (`--listen` flag overrides) |
| `DATA_DIR` | `/opt/server-monitor/data` | Persistent history directory (`--data-dir` flag overrides) |
| `API_KEY` | `""` | API key for Web UI unlock and API protection (`--api-key` flag overrides) |
| `PUBLIC_IP` | `""` | Optional IP badge shown in the header (`--public-ip` flag overrides) |
| `DASHBOARD_URL` | `""` | Optional URL included inside alert emails |
| `WATCHED_SERVICES` | `caddy,docker,tailscaled,ssh,server-monitor` | Comma-separated systemd units to monitor |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_USER` / `SMTP_PASS` | `""` / `465` | Outbound SMTP credentials |
| `SMTP_FROM` / `ALERT_EMAIL_TO` | `SMTP_USER` | Sender and comma-separated recipient addresses |
| `SMTP_TLS_MODE` | `auto` | `auto`, `ssl`, `starttls`, or `none` |
| `ALERT_COOLDOWN` | `30m` | Minimum interval before re-alerting the same severity |
| `ALERT_WEBHOOK_URL` | `""` | Optional webhook URL (auto-formats for Feishu/Lark, DingTalk, or generic JSON) |

## API Endpoints

- `GET /api/health` — liveness status, version, uptime, and `authRequired` (public)
- `GET /api/auth/status` — returns `{authRequired, authenticated}` (public)
- `POST /api/auth/login` — verify `{apiKey}` and set `HttpOnly` session cookie (public, rate-limited)
- `POST /api/auth/logout` — clear session cookie (public)
- `GET /api/snapshot` — full current server snapshot (auth required)
- `GET /api/history?range=15m|1h|6h|24h|7d` — historical time-series points (auth required)
- `GET /api/stream` — Server-Sent Events stream pushing `event: snapshot` every 2 seconds (auth required)
- `GET /api/alerts/status` — alert configuration status (masked recipients), thresholds, and recent events (auth required)
- `POST /api/alerts/test` — send a test notification over configured channels (auth required)

## Local Development

```bash
make test          # Run unit tests
make vet           # Run go vet
make build-linux   # Cross-compile static linux/amd64 binary to build/
```

## Deployment

### 1. Upload binary and systemd service

```bash
bash deploy/deploy.sh user@your-server
# or: make deploy HOST=user@your-server
```

On the first deploy, `deploy.sh` installs `deploy/server-monitor.service.example` to `/etc/systemd/system/server-monitor.service`. Edit it to set `PUBLIC_IP`, `WATCHED_SERVICES`, or `ALERT_WEBHOOK_URL`, then run:

```bash
systemctl daemon-reload && systemctl restart server-monitor
```

Subsequent deploys preserve your existing `/etc/systemd/system/server-monitor.service`.

### 2. Expose via Caddy + HTTPS

1. Point a DNS A record (if using Cloudflare, keep it **DNS-only** so Caddy issues TLS directly and SSE streams without proxy buffering) to your server IP.
2. Copy `deploy/Caddyfile.example` into `/etc/caddy/Caddyfile` and replace `<YOUR_DOMAIN>` (authentication is handled natively by `API_KEY`).
3. Validate and reload:

```bash
caddy validate --config /etc/caddy/Caddyfile && systemctl reload caddy
```
