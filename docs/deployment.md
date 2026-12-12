# Deployment and exposure

Aegis-API-MCP is a read-only-by-configuration bridge: every reachable upstream
operation is a named tool declared in `configs/*.json`. This document covers the
shipped Compose deployments, what each one exposes, and how to verify it.

## Exposure model

| Deployment | Files | Transport | Published address | Auth |
| --- | --- | --- | --- | --- |
| Default | `docker-compose.yml` | cleartext SSE | `127.0.0.1:8443` | bearer `api_keys` per prefix |
| LAN | `docker-compose.yml` + `docker-compose.tls.yml` | TLS SSE | `${AEGIS_SSE_BIND:-0.0.0.0}:8443` | bearer `api_keys` per prefix |

The container always listens on all interfaces inside its namespace. The host
publish address is the security boundary, and the default deployment publishes on
loopback only. Anything reachable from another host requires the TLS override.

Both deployments:

- mount `./configs` read-only (`:ro`), so a compromised process cannot rewrite
  the tool surface it was started with
- run with a read-only root filesystem, `cap_drop: ALL`,
  `no-new-privileges:true`, and a 10 MB `/tmp` tmpfs
- run as the distroless `nonroot` user (uid 65532)

## Default install (loopback only)

```bash
docker compose pull
docker compose up -d
docker compose logs -f aegis-api-mcp
```

Clients connect to `http://127.0.0.1:8443/mcp/<prefix>/sse` with
`Authorization: Bearer <api key from configs/<prefix>.json>`.

Verify the rendered deployment before trusting it:

```bash
docker compose config --format json |
  jq '.services["aegis-api-mcp"].ports[0] | {host_ip, published, target}'
# {"host_ip": "127.0.0.1", "published": "8443", "target": 8443}
```

`docker compose config` is authoritative: it applies variable defaults, so it
shows the address Docker will actually bind. If `host_ip` is `0.0.0.0` while
`AEGIS_SSE_DISABLE_TLS` is `true`, stop and use the TLS override instead.

CI asserts the same properties on every pull request
(`.github/workflows/docker-publish.yml`, step "Assert the default deployment
stays on loopback"), and `internal/release/compose_defaults_test.go` asserts them
at the file level.

## LAN install (authenticated TLS)

1. Place a certificate and key that clients trust:

```text
./certs/tls.crt
./certs/tls.key
```

For a lab or evaluation deployment, generate a private local CA and a
certificate for the address clients use. This is a synthetic fixture, not a
public certificate:

```bash
openssl req -x509 -newkey rsa:2048 -nodes -days 30 \
  -keyout certs/tls.key -out certs/tls.crt \
  -subj "/CN=aegis.internal.example" \
  -addext "subjectAltName=DNS:aegis.internal.example"
chmod 644 certs/tls.crt
chmod 640 certs/tls.key
```

The container runs as uid 65532, so the key must be readable by that uid. A
short-lived fixture certificate is fine for verification; use your PKI's
certificate for a real LAN deployment.

2. Start with the override, keeping TLS on:

```bash
AEGIS_SSE_BASE_URL=https://aegis.internal.example:8443 \
AEGIS_SSE_BIND=0.0.0.0 \
  docker compose -f docker-compose.yml -f docker-compose.tls.yml up -d
```

`AEGIS_SSE_BASE_URL` is required by the override and must be the `https://` URL
clients use; the gateway refuses to start when the scheme and TLS mode disagree.
`AEGIS_SSE_BIND` selects the publish address, which is what actually decides
which networks can reach the listener.

3. Verify:

```bash
# unauthenticated requests are rejected
curl -sS -o /dev/null -w '%{http_code}\n' \
  --cacert certs/tls.crt https://aegis.internal.example:8443/mcp/github/sse
# 401

# the TLS handshake uses the certificate you deployed
openssl s_client -connect aegis.internal.example:8443 \
  -servername aegis.internal.example -CAfile certs/tls.crt </dev/null 2>/dev/null |
  openssl x509 -noout -subject -issuer

# a permitted read-only tool call succeeds with a configured key
curl -sS -N --max-time 5 --cacert certs/tls.crt \
  -H "Authorization: Bearer $AEGIS_KEY" \
  https://aegis.internal.example:8443/mcp/github/sse
```

## Verifying a build

`scripts/smoke-local.sh` runs a clean-install smoke against a real image using
only local synthetic fixtures: a synthetic read-only upstream container, a
locally generated certificate, and the gateway itself. It asserts the published
address, that a non-loopback address cannot reach the cleartext listener,
unauthenticated and wrongly keyed rejection, one permitted read-only tool call,
and the TLS handshake plus rejection path.

```bash
# build from this checkout and smoke it
scripts/smoke-local.sh

# smoke an already-published commit-tagged image instead
AEGIS_SMOKE_IMAGE=ghcr.io/nextgridit-team/aegis-api-mcp:sha-<commit> \
  scripts/smoke-local.sh
```

The container job runs the same script against the image it just built, so a
passing pull request means the shipped image satisfied these checks.

## Operational limits

- One process serves one `configs/` directory. Reloading on file change keeps the
  previous configuration when a new file is invalid.
- Do not widen `AEGIS_SSE_BIND` in the default files. Widening the default file
  in place leaves cleartext exposed and skips the TLS review path.
- Keep `./configs` owned by the operator, mode `600` for files that contain
  upstream credentials. The container only needs read access.

## Backup

`./configs`, `./certs` and the deployment environment are the whole durable
state; the gateway keeps nothing else. The procedure, the archive permissions,
the restore ordering and the drill are in [backup.md](backup.md).

## Upgrade

An upgrade pins a newer image and restarts the service:

```bash
AEGIS_IMAGE_TAG=sha-<new commit> docker compose pull
AEGIS_IMAGE_TAG=sha-<new commit> docker compose up -d
docker compose exec aegis-api-mcp --version
```

The last command prints `Aegis-API-MCP sha-<new commit>`; if it prints a
different commit, the host is not running the image that was requested. Then
re-run the render check above, confirm the published address, and make one
permitted read-only tool call. A release is only qualified once the upgrade has
been performed and recorded; see [releases.md](releases.md).

## Rollback

Both deployments pin an image with `AEGIS_IMAGE_TAG`:

```bash
AEGIS_IMAGE_TAG=sha-<previous commit> docker compose pull
AEGIS_IMAGE_TAG=sha-<previous commit> docker compose up -d
```

After rolling back, re-run the render check above and confirm the published
address matches the exposure you intended.
