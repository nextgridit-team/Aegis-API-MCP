#!/usr/bin/env bash
# Clean-install smoke for the scoped Aegis API gateway.
#
# Everything this script talks to is local and synthetic:
#   - a synthetic read-only upstream container on a private Docker network
#   - a locally generated certificate authority for the TLS case
#   - the gateway image built from this checkout
#
# It asserts, against the real image and the real transport:
#   1. the published address is loopback only in the default (cleartext) case
#   2. a non-loopback address cannot reach the cleartext listener
#   3. unauthenticated and wrongly keyed requests are rejected
#   4. a permitted read-only tool call returns the synthetic document
#   5. the TLS deployment serves a certificate the client trusts and still
#      rejects unauthenticated requests
#
# Usage: scripts/smoke-local.sh
# Requires: docker, go, curl, openssl.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
# Set AEGIS_SMOKE_IMAGE to test a published image (for example a commit-tagged
# GHCR build); otherwise the image is built from this checkout.
image="${AEGIS_SMOKE_IMAGE:-aegis-smoke:local}"
network="aegis-smoke-net-$$"
upstream_name="aegis-smoke-upstream"
plain_name="aegis-smoke-plain"
tls_name="aegis-smoke-tls"
plain_port="${AEGIS_SMOKE_PORT:-19443}"
tls_port="${AEGIS_SMOKE_TLS_PORT:-19444}"
SSE_PID=""

cleanup() {
  stop_sse
  docker rm -f "$plain_name" "$tls_name" "$upstream_name" >/dev/null 2>&1 || true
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
  local port="$1"
  for _ in $(seq 1 50); do
    if (exec 3<>"/dev/tcp/127.0.0.1/${port}") 2>/dev/null; then
      exec 3>&- 3<&-
      return 0
    fi
    sleep 0.2
  done
  return 1
}

SSE_PID=""
SSE_SESSION=""

start_sse() {
  local url="$1" tls_flag="$2" key="$3" stream="$4"
  : >"$stream"
  # shellcheck disable=SC2086
  curl -sS -N --max-time 30 $tls_flag -H "Authorization: Bearer ${key}" "$url" >"$stream" &
  SSE_PID=$!
  for _ in $(seq 1 50); do
    if grep -q 'sessionId=' "$stream" 2>/dev/null; then
      break
    fi
    sleep 0.2
  done
  SSE_SESSION="$(grep -o 'sessionId=[0-9a-f-]*' "$stream" | head -1 | cut -d= -f2)"
}

stop_sse() {
  if [ -n "${SSE_PID}" ]; then
    kill "$SSE_PID" >/dev/null 2>&1 || true
    wait "$SSE_PID" 2>/dev/null || true
    SSE_PID=""
  fi
}

wait_for_document() {
  local stream="$1"
  for _ in $(seq 1 50); do
    if grep -q 'synthetic-item' "$stream" 2>/dev/null; then
      return 0
    fi
    sleep 0.2
  done
  return 1
}

mkdir -p "$work/configs" "$work/certs" "$work/upstream"

cat >"$work/configs/synthetic.json" <<'JSON'
{
  "mcp_prefix": "synthetic",
  "base_url": "http://synthetic-upstream:8080",
  "api_keys": ["smoke-synthetic-key"],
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

openssl req -x509 -newkey rsa:2048 -nodes -days 2 \
  -keyout "$work/certs/tls.key" -out "$work/certs/tls.crt" \
  -subj "/CN=aegis.internal.example" \
  -addext "subjectAltName=DNS:aegis.internal.example,IP:127.0.0.1" >/dev/null 2>&1
chmod 644 "$work/certs/tls.crt" "$work/certs/tls.key"

if [ -n "${AEGIS_SMOKE_IMAGE:-}" ]; then
  printf '==> using image %s\n' "$image"
  docker pull "$image" >/dev/null 2>&1 || docker image inspect "$image" >/dev/null
else
  printf '==> building %s\n' "$image"
  docker build --tag "$image" "$repo_root" >/dev/null
fi

docker rm -f "$plain_name" "$tls_name" "$upstream_name" >/dev/null 2>&1 || true
docker network rm "$network" >/dev/null 2>&1 || true
docker network create "$network" >/dev/null

# --- synthetic upstream -----------------------------------------------------
docker run -d --network "$network" --network-alias synthetic-upstream --name "$upstream_name" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --entrypoint /upstream \
  -v "$work/upstream.bin:/upstream:ro" \
  gcr.io/distroless/static-debian12:nonroot >/dev/null

# --- default deployment: cleartext, loopback publish only -------------------
docker run -d --network "$network" --name "$plain_name" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --tmpfs /tmp:size=10m,mode=1777 \
  -p "127.0.0.1:${plain_port}:8443" \
  -v "$work/configs:/configs:ro" \
  -e AEGIS_TRANSPORT=sse \
  -e AEGIS_CONFIGS_DIR=/configs \
  -e AEGIS_SSE_ADDR=:8443 \
  -e "AEGIS_SSE_BASE_URL=http://127.0.0.1:${plain_port}" \
  -e AEGIS_SSE_BASE_PATH=/mcp \
  -e AEGIS_SSE_DISABLE_TLS=true \
  "$image" >/dev/null

wait_for_port "$plain_port" || fail "cleartext listener did not come up"

published="$(docker port "$plain_name" 8443/tcp)"
case "$published" in
  127.0.0.1:*) pass "cleartext publishes on loopback only (${published})" ;;
  *) fail "cleartext published on ${published}, expected loopback only" ;;
esac

lan_addr="$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -1 || true)"
if [ -n "${lan_addr}" ]; then
  if curl -sS -m 2 -o /dev/null "http://${lan_addr}:${plain_port}/mcp/synthetic/sse" 2>/dev/null; then
    fail "cleartext listener answered on the non-loopback address ${lan_addr}"
  fi
  pass "cleartext listener is unreachable from ${lan_addr}"
fi

code="$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:${plain_port}/mcp/synthetic/sse")"
[ "$code" = "401" ] || fail "unauthenticated cleartext request returned ${code}, expected 401"
pass "unauthenticated cleartext request rejected"

code="$(curl -sS -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer wrong-key' \
  "http://127.0.0.1:${plain_port}/mcp/synthetic/sse")"
[ "$code" = "401" ] || fail "wrongly keyed request returned ${code}, expected 401"
pass "wrongly keyed request rejected"

start_sse "http://127.0.0.1:${plain_port}/mcp/synthetic/sse" "" "smoke-synthetic-key" "$work/plain-stream"
session="$SSE_SESSION"
[ -n "${session}" ] || fail "cleartext SSE stream did not return a session"
message_url="http://127.0.0.1:${plain_port}/mcp/synthetic/message?sessionId=${session}"
response="$(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer smoke-synthetic-key" \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoke","version":"1"}}}' \
  "$message_url")"
[ "$response" = "202" ] || fail "SSE initialize POST returned ${response}"

curl -sS -o /dev/null -H "Authorization: Bearer smoke-synthetic-key" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  "$message_url"

tool_status="$(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer smoke-synthetic-key" \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"synthetic_read_item","arguments":{"item":"alpha"}}}' \
  "$message_url")"
[ "$tool_status" = "202" ] || fail "tool call POST returned ${tool_status}"

wait_for_document "$work/plain-stream" || fail "read-only tool call did not return the synthetic document"
stop_sse
pass "permitted read-only tool call returned the synthetic document"

# --- LAN deployment: TLS, still requires a bearer key -----------------------
docker run -d --network "$network" --name "$tls_name" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --tmpfs /tmp:size=10m,mode=1777 \
  -p "127.0.0.1:${tls_port}:8443" \
  -v "$work/configs:/configs:ro" \
  -v "$work/certs:/certs:ro" \
  -e AEGIS_TRANSPORT=sse \
  -e AEGIS_CONFIGS_DIR=/configs \
  -e AEGIS_SSE_ADDR=:8443 \
  -e "AEGIS_SSE_BASE_URL=https://127.0.0.1:${tls_port}" \
  -e AEGIS_SSE_BASE_PATH=/mcp \
  -e AEGIS_SSE_DISABLE_TLS=false \
  -e AEGIS_SSE_TLS_CERT_FILE=/certs/tls.crt \
  -e AEGIS_SSE_TLS_KEY_FILE=/certs/tls.key \
  "$image" >/dev/null

wait_for_port "$tls_port" || fail "TLS listener did not come up"

handshake="$(openssl s_client -connect "127.0.0.1:${tls_port}" \
  -servername aegis.internal.example -CAfile "$work/certs/tls.crt" </dev/null 2>/dev/null |
  openssl x509 -noout -subject 2>/dev/null || true)"
case "$handshake" in
  *aegis.internal.example*) pass "TLS handshake presents the trusted local certificate" ;;
  *) fail "TLS handshake did not present the trusted certificate: ${handshake}" ;;
esac

code="$(curl -sS -o /dev/null -w '%{http_code}' --cacert "$work/certs/tls.crt" \
  "https://127.0.0.1:${tls_port}/mcp/synthetic/sse")"
[ "$code" = "401" ] || fail "unauthenticated TLS request returned ${code}, expected 401"
pass "unauthenticated TLS request rejected"

start_sse "https://127.0.0.1:${tls_port}/mcp/synthetic/sse" \
  "--cacert $work/certs/tls.crt" "smoke-synthetic-key" "$work/tls-stream"
tls_session="$SSE_SESSION"
[ -n "${tls_session}" ] || fail "TLS SSE stream did not return a session"
tls_message_url="https://127.0.0.1:${tls_port}/mcp/synthetic/message?sessionId=${tls_session}"
curl -sS -o /dev/null --cacert "$work/certs/tls.crt" -H "Authorization: Bearer smoke-synthetic-key" \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoke","version":"1"}}}' \
  "$tls_message_url"
curl -sS -o /dev/null --cacert "$work/certs/tls.crt" -H "Authorization: Bearer smoke-synthetic-key" \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  "$tls_message_url"
curl -sS -o /dev/null --cacert "$work/certs/tls.crt" -H "Authorization: Bearer smoke-synthetic-key" \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"synthetic_read_item","arguments":{"item":"alpha"}}}' \
  "$tls_message_url"

wait_for_document "$work/tls-stream" || fail "TLS read-only tool call did not return the synthetic document"
stop_sse
pass "TLS read-only tool call returned the synthetic document"

printf '\nall clean-install smoke checks passed\n'
