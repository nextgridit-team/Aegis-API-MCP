#!/usr/bin/env bash
# Backup and restore drill for the scoped Aegis API gateway.
#
# Everything here is local and synthetic: a synthetic read-only upstream
# container, a temporary config directory, and the gateway image (built from this
# checkout unless AEGIS_DRILL_IMAGE is set).
#
# The drill proves the procedure in docs/backup.md:
#   1. the live deployment serves one permitted read-only tool for key A
#   2. a backup of ./configs (and ./certs when present) restores byte-identical
#      files and is written owner-only
#   3. after the config is rewritten to rotate the key, the old key is refused
#   4. after restoring the backup, the old key works again and the tool call
#      still returns the synthetic document
#
# It does not test upstream traffic beyond the local fixture and makes no
# external requests.
#
# Usage: scripts/backup-restore-drill.sh
# Requires: docker, go, curl, tar, sha256sum.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
image="${AEGIS_DRILL_IMAGE:-aegis-backup-drill:local}"
network="aegis-backup-net-$$"
upstream_name="aegis-backup-upstream"
gateway_name="aegis-backup-gateway"
port="${AEGIS_DRILL_PORT:-19445}"
SSE_PID=""

cleanup() {
  stop_sse
  docker rm -f "$gateway_name" "$upstream_name" >/dev/null 2>&1 || true
  docker network rm "$network" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}

pass() {
  printf 'ok: %s\n' "$*"
}

wait_for_port() {
  local target="$1"
  for _ in $(seq 1 50); do
    if (exec 3<>"/dev/tcp/127.0.0.1/${target}") 2>/dev/null; then
      exec 3>&- 3<&-
      return 0
    fi
    sleep 0.2
  done
  return 1
}

stop_sse() {
  if [ -n "${SSE_PID}" ]; then
    kill "${SSE_PID}" >/dev/null 2>&1 || true
    wait "${SSE_PID}" 2>/dev/null || true
    SSE_PID=""
  fi
}

SSE_SESSION=""

start_sse() {
  local key="$1" stream="$2"
  : >"$stream"
  curl -sS -N --max-time 30 -H "Authorization: Bearer ${key}" \
    "http://127.0.0.1:${port}/mcp/synthetic/sse" >"$stream" &
  SSE_PID=$!
  for _ in $(seq 1 50); do
    if grep -q 'sessionId=' "$stream" 2>/dev/null; then
      break
    fi
    sleep 0.2
  done
  SSE_SESSION="$(grep -o 'sessionId=[0-9a-f-]*' "$stream" | head -1 | cut -d= -f2)"
}

# call_tool sends one read-only tool call on a fresh session and reports whether
# the synthetic document arrived. $1 is the bearer key.
call_tool() {
  local key="$1" stream="$2"
  start_sse "$key" "$stream"
  [ -n "${SSE_SESSION}" ] || { stop_sse; return 1; }
  local message_url="http://127.0.0.1:${port}/mcp/synthetic/message?sessionId=${SSE_SESSION}"
  curl -sS -o /dev/null -H "Authorization: Bearer ${key}" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"drill","version":"1"}}}' \
    "$message_url"
  curl -sS -o /dev/null -H "Authorization: Bearer ${key}" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","method":"notifications/initialized"}' "$message_url"
  curl -sS -o /dev/null -H "Authorization: Bearer ${key}" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"synthetic_read_item","arguments":{"item":"alpha"}}}' \
    "$message_url"
  for _ in $(seq 1 50); do
    if grep -q 'synthetic-item' "$stream" 2>/dev/null; then
      stop_sse
      return 0
    fi
    sleep 0.2
  done
  stop_sse
  return 1
}

# status probes an authorized request that returns immediately: a POST to the
# message endpoint without a session is 401 for a key the prefix does not accept
# and 400 once the key is authorized. Probing /sse with a valid key would open a
# stream and hang, so the message endpoint is used instead.
status() {
  curl -sS --max-time 5 -o /dev/null -w '%{http_code}' -X POST \
    -H "Authorization: Bearer $1" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"ping"}' \
    "http://127.0.0.1:${port}/mcp/synthetic/message"
}

write_config() {
  local key="$1"
  cat >"$work/configs/synthetic.json" <<JSON
{
  "mcp_prefix": "synthetic",
  "base_url": "http://synthetic-upstream:8080",
  "api_keys": ["${key}"],
  "timeout_seconds": 5,
  "exposed_endpoints": [
    {
      "path": "/items/{item}",
      "method": "GET",
      "mcp_tool_name": "synthetic_read_item",
      "description": "Reads one synthetic item."
    }
  ]
}
JSON
}

mkdir -p "$work/configs" "$work/upstream" "$work/backup"

cat >"$work/upstream/go.mod" <<'GOMOD'
module synthetic-upstream

go 1.23
GOMOD

cat >"$work/upstream/main.go" <<'GO'
package main

import (
	"log"
	"net/http"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/items/alpha", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"alpha","name":"synthetic-item"}`))
	})
	log.Print("synthetic upstream ready")
	log.Fatal(http.ListenAndServe("0.0.0.0:8080", mux))
}
GO

(cd "$work/upstream" && CGO_ENABLED=0 go build -buildvcs=false -o "$work/upstream.bin" .)

if [ -n "${AEGIS_DRILL_IMAGE:-}" ]; then
  printf '==> using image %s\n' "$image"
  docker image inspect "$image" >/dev/null 2>&1 || docker pull "$image" >/dev/null
else
  printf '==> building %s\n' "$image"
  docker build --tag "$image" "$repo_root" >/dev/null
fi

write_config "drill-key-a"

docker network create "$network" >/dev/null
docker run -d --network "$network" --network-alias synthetic-upstream --name "$upstream_name" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --entrypoint /upstream -v "$work/upstream.bin:/upstream:ro" \
  gcr.io/distroless/static-debian12:nonroot >/dev/null

docker run -d --network "$network" --name "$gateway_name" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --tmpfs /tmp:size=10m,mode=1777 \
  -p "127.0.0.1:${port}:8443" \
  -v "$work/configs:/configs:ro" \
  -e AEGIS_TRANSPORT=sse -e AEGIS_CONFIGS_DIR=/configs -e AEGIS_SSE_ADDR=:8443 \
  -e "AEGIS_SSE_BASE_URL=http://127.0.0.1:${port}" -e AEGIS_SSE_BASE_PATH=/mcp \
  -e AEGIS_SSE_DISABLE_TLS=true \
  "$image" >/dev/null

wait_for_port "$port" || fail "gateway did not come up"
call_tool "drill-key-a" "$work/baseline-stream" || fail "baseline read-only call did not return the synthetic document"
pass "baseline: key A serves one permitted read-only call"

# --- backup -----------------------------------------------------------------

[ "$(status "not-a-key")" = "401" ] || fail "unkeyed request was not rejected before the backup"
config_sha="$(sha256sum "$work/configs/synthetic.json" | cut -d' ' -f1)"
tar -C "$work" -czf "$work/backup/configs.tar.gz" configs
chmod 600 "$work/backup/configs.tar.gz"
archive_sha="$(sha256sum "$work/backup/configs.tar.gz" | cut -d' ' -f1)"
mode="$(stat -c '%a' "$work/backup/configs.tar.gz")"
[ "$mode" = "600" ] || fail "backup archive is mode ${mode}, expected 600 (it holds credentials)"
pass "backup written owner-only (archive ${archive_sha}, config ${config_sha})"

# --- rotate the key, then lose the file -------------------------------------

write_config "drill-key-b"
for _ in $(seq 1 50); do
  [ "$(status "drill-key-b")" != "401" ] && break
  sleep 0.2
done
[ "$(status "drill-key-a")" = "401" ] || fail "the rotated key did not revoke key A"
[ "$(status "drill-key-b")" != "401" ] || fail "the new key did not start working"
pass "rotation: key A revoked, key B accepted"

# --- restore ----------------------------------------------------------------

rm -f "$work/configs/synthetic.json"
tar -C "$work" -xzf "$work/backup/configs.tar.gz"
restored_sha="$(sha256sum "$work/configs/synthetic.json" | cut -d' ' -f1)"
[ "$restored_sha" = "$config_sha" ] ||
  fail "the restore produced ${restored_sha}, expected ${config_sha}"

# A bulk replace (delete, then extract) is not guaranteed to be noticed by the
# hot-reload watcher: in this drill the prefix disappeared on delete and did not
# come back on extract. Restart the container so the startup scan rebuilds the
# access map from the restored files, which is what docs/backup.md prescribes.
docker restart "$gateway_name" >/dev/null
wait_for_port "$port" || fail "the gateway did not come back after the restore"
for _ in $(seq 1 50); do
  [ "$(status "drill-key-a")" != "401" ] && break
  sleep 0.2
done
status_a="$(status "drill-key-a")"
status_b="$(status "drill-key-b")"
[ "$status_b" = "401" ] ||
  fail "the restored config still accepts the rotated key (key A: ${status_a}, key B: ${status_b})"
call_tool "drill-key-a" "$work/restored-stream" || fail "the restored key could not make the read-only call"
pass "restore: config bytes match the backup (${restored_sha}) and key A works again"

printf '\nbackup and restore drill passed\n'
