#!/usr/bin/env bash
# Upgrade and rollback drill for the scoped Aegis API gateway.
#
# Everything here is local and synthetic: a synthetic read-only upstream
# container, a temporary config directory, and two published gateway images
# pinned by digest. No request leaves the host.
#
# The drill proves the upgrade and rollback parts of docs/releases.md on one
# host, using the shipped Compose deployment (not a hand-built `docker run`):
#   1. the previous image serves one permitted read-only call for key A
#   2. `docker compose up -d` with the candidate image replaces the container,
#      keeps the mounted config byte-identical, and the same call still works
#   3. the candidate image reports its own commit, so the upgrade is visible
#   4. `docker compose up -d` back to the previous image restores the previous
#      identity and the same call still works
#
# Usage: scripts/upgrade-rollback-drill.sh <previous-image> <candidate-image>
#   Both arguments should be digest-pinned references, e.g.
#   ghcr.io/nextgridit-team/aegis-api-mcp@sha256:<digest>
#
# Requires: docker (with the compose plugin), go, curl, sha256sum.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  printf 'usage: %s <previous-image> <candidate-image>\n' "$0" >&2
  exit 2
fi

previous_image="$1"
candidate_image="$2"

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
network="aegis-upgrade-net-$$"
upstream_name="aegis-upgrade-upstream"
project="aegis-upgrade-$$"
port="${AEGIS_DRILL_PORT:-19446}"
SSE_PID=""

cleanup() {
  stop_sse
  docker compose -p "$project" -f "$work/compose.yml" down --remove-orphans >/dev/null 2>&1 || true
  docker rm -f "$upstream_name" >/dev/null 2>&1 || true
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
  for _ in $(seq 1 75); do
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
# and 400 once the key is authorized.
status() {
  curl -sS --max-time 5 -o /dev/null -w '%{http_code}' -X POST \
    -H "Authorization: Bearer $1" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"ping"}' \
    "http://127.0.0.1:${port}/mcp/synthetic/message"
}

# identity prints the release identity the image reports for itself.
identity() {
  docker run --rm --network none "$1" --version 2>/dev/null | tail -1
}

# deploy brings the Compose project up with $1 as the image and waits for the
# published port. Operators change the image tag and re-run `up -d`; the volume
# and the published address stay the same.
deploy() {
  local image="$1"
  AEGIS_DRILL_IMAGE="$image" docker compose -p "$project" -f "$work/compose.yml" up -d --quiet-pull >/dev/null
  wait_for_port "$port" || fail "gateway did not come up on ${image}"
}

mkdir -p "$work/configs" "$work/upstream"

cat >"$work/compose.yml" <<YAML
services:
  aegis-api-mcp:
    image: \${AEGIS_DRILL_IMAGE}
    container_name: ${project}-gateway
    environment:
      AEGIS_TRANSPORT: sse
      AEGIS_CONFIGS_DIR: /configs
      AEGIS_SSE_ADDR: ":8443"
      AEGIS_SSE_BASE_URL: http://127.0.0.1:${port}
      AEGIS_SSE_BASE_PATH: /mcp
      AEGIS_SSE_DISABLE_TLS: "true"
    ports:
      - "127.0.0.1:${port}:8443"
    volumes:
      - type: bind
        source: ${work}/configs
        target: /configs
        read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    read_only: true
    tmpfs:
      - /tmp:size=10m,mode=1777
    networks:
      - drill
  synthetic-upstream:
    image: gcr.io/distroless/static-debian12:nonroot
    entrypoint: ["/upstream"]
    container_name: ${upstream_name}
    volumes:
      - type: bind
        source: ${work}/upstream.bin
        target: /upstream
        read_only: true
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    networks:
      drill:
        aliases:
          - synthetic-upstream
networks:
  drill:
    name: ${network}
YAML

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

cat >"$work/configs/synthetic.json" <<'JSON'
{
  "mcp_prefix": "synthetic",
  "base_url": "http://synthetic-upstream:8080",
  "api_keys": ["drill-key-a"],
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

printf '==> previous  %s\n' "$previous_image"
printf '==> candidate %s\n' "$candidate_image"

previous_identity="$(identity "$previous_image")"
candidate_identity="$(identity "$candidate_image")"
[ -n "$previous_identity" ] || fail "previous image reported no identity"
[ -n "$candidate_identity" ] || fail "candidate image reported no identity"
[ "$previous_identity" != "$candidate_identity" ] ||
  fail "both images report ${previous_identity}; there is nothing to upgrade"
pass "previous image ${previous_identity}"
pass "candidate image ${candidate_identity}"

config_sha="$(sha256sum "$work/configs/synthetic.json" | cut -d' ' -f1)"
pass "deployment config ${config_sha}"

# --- baseline on the previous image -----------------------------------------

deploy "$previous_image"
[ "$(status drill-key-a)" != "401" ] || fail "the previous image rejected the configured key"
[ "$(status not-a-key)" = "401" ] || fail "the previous image did not reject an unconfigured key"
call_tool "drill-key-a" "$work/before-stream" || fail "the previous image could not make the read-only call"
pass "baseline: ${previous_identity} serves the permitted read-only call"

# --- upgrade -----------------------------------------------------------------

deploy "$candidate_image"
after_upgrade_sha="$(sha256sum "$work/configs/synthetic.json" | cut -d' ' -f1)"
[ "$after_upgrade_sha" = "$config_sha" ] || fail "the upgrade changed the mounted config (${after_upgrade_sha})"
reported="$(docker compose -p "$project" -f "$work/compose.yml" exec -T aegis-api-mcp /usr/local/bin/aegis-api-mcp --version 2>/dev/null | tail -1)"
[ "$reported" = "$candidate_identity" ] ||
  fail "the running container reports '${reported}', expected '${candidate_identity}'"
[ "$(status drill-key-a)" != "401" ] || fail "the upgraded image rejected the configured key"
[ "$(status not-a-key)" = "401" ] || fail "the upgraded image did not reject an unconfigured key"
call_tool "drill-key-a" "$work/after-upgrade-stream" || fail "the upgraded image could not make the read-only call"
pass "upgrade: running ${reported}, config unchanged, read-only call still served"

# --- rollback ----------------------------------------------------------------

deploy "$previous_image"
after_rollback_sha="$(sha256sum "$work/configs/synthetic.json" | cut -d' ' -f1)"
[ "$after_rollback_sha" = "$config_sha" ] || fail "the rollback changed the mounted config (${after_rollback_sha})"
reported="$(docker compose -p "$project" -f "$work/compose.yml" exec -T aegis-api-mcp /usr/local/bin/aegis-api-mcp --version 2>/dev/null | tail -1)"
[ "$reported" = "$previous_identity" ] ||
  fail "the rolled-back container reports '${reported}', expected '${previous_identity}'"
[ "$(status drill-key-a)" != "401" ] || fail "the rolled-back image rejected the configured key"
call_tool "drill-key-a" "$work/after-rollback-stream" || fail "the rolled-back image could not make the read-only call"
pass "rollback: running ${reported}, config unchanged, read-only call still served"

printf '\nprevious_image=%s\nprevious_identity=%s\ncandidate_image=%s\ncandidate_identity=%s\nconfig_sha256=%s\n\nupgrade and rollback drill passed\n' \
  "$previous_image" "$previous_identity" "$candidate_image" "$candidate_identity" "$config_sha"
