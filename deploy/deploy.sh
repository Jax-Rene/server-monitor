#!/usr/bin/env bash
set -euo pipefail

HOST="${1:-${DEPLOY_HOST:-}}"
if [[ -z "$HOST" ]]; then
  echo "Usage: $0 <user@host>   (or set DEPLOY_HOST)" >&2
  exit 1
fi

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN_OUT="$ROOT_DIR/build/server-monitor-linux-amd64"

echo "==> Running unit tests..."
(cd "$ROOT_DIR" && go test -v ./...)

echo "==> Cross-compiling static Linux amd64 binary..."
mkdir -p "$ROOT_DIR/build"
(cd "$ROOT_DIR" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o "$BIN_OUT" .)
ls -lh "$BIN_OUT"

echo "==> Uploading binary to $HOST..."
ssh "$HOST" "mkdir -p /opt/server-monitor/data"
scp "$BIN_OUT" "$HOST:/opt/server-monitor/server-monitor.new"
ssh "$HOST" "chmod 755 /opt/server-monitor/server-monitor.new && mv /opt/server-monitor/server-monitor.new /opt/server-monitor/server-monitor"

# Install the example systemd unit only if none exists yet, so host-specific env vars are preserved.
if ! ssh "$HOST" "test -f /etc/systemd/system/server-monitor.service"; then
  echo "==> Installing initial /etc/systemd/system/server-monitor.service from example..."
  scp "$ROOT_DIR/deploy/server-monitor.service.example" "$HOST:/etc/systemd/system/server-monitor.service"
  echo "    Reminder: review /etc/systemd/system/server-monitor.service to set PUBLIC_IP, WATCHED_SERVICES, or ALERT_WEBHOOK_URL."
fi

echo "==> Restarting server-monitor on $HOST..."
ssh "$HOST" "systemctl daemon-reload && systemctl enable server-monitor && systemctl restart server-monitor"

echo "==> Done! Checking status..."
ssh "$HOST" "systemctl is-active server-monitor && sleep 2 && curl -sf http://127.0.0.1:18087/api/health"
echo
