# Backup and restore

What this deployment needs to survive a host loss is small and entirely
file-based. The gateway keeps no database and no durable session state: an SSE
session lives in memory and is gone when the process restarts. Everything that
matters is the configuration directory, the certificate directory when TLS is
used, and the deployment environment that pins the image.

## What to back up

| Path | Why | Contains secrets |
| --- | --- | --- |
| `./configs/` | the whole tool surface: prefixes, routes, upstream auth, the bearer keys clients use | yes: upstream credentials and MCP `api_keys` |
| `./certs/` (TLS deployment only) | `tls.crt` and `tls.key` for the LAN listener | yes: the private key |
| `docker-compose.yml`, `docker-compose.tls.yml`, `AEGIS_IMAGE_TAG`, `AEGIS_SSE_BASE_URL`, `AEGIS_SSE_BIND`, `AEGIS_SSE_PORT` | reproduces the deployment on a new host | no, but they name the exact image |

Do not back up the container filesystem, the `/tmp` tmpfs or the audit stream.
The audit stream is an operational log, not state: ship it to your log store
instead of restoring it, and remember it deliberately contains no keys, URLs or
bodies (see [audit.md](audit.md)).

## Taking a backup

The archive holds credentials, so it is written owner-only and stored away from
the host:

```bash
umask 077
tar -C . -czf aegis-backup-$(date -u +%Y%m%dT%H%M%SZ).tar.gz configs certs
sha256sum aegis-backup-*.tar.gz > aegis-backup.sha256
```

`umask 077` makes the archive and its checksum `600`; the drill below asserts
that, because a world-readable archive of `configs/` is a credential leak. Keep
the checksum with the archive and verify it before every restore:

```bash
sha256sum -c aegis-backup.sha256
```

Back up before a key rotation, not after: the point of a backup taken before a
rotation is that it still holds the key the rotation is about to retire.

## Restoring

A restore is a replace, not an edit. Stop the service first, replace the files,
then start it so the startup scan builds the access map from exactly the files on
disk:

```bash
docker compose down
tar -C . -xzf aegis-backup-<stamp>.tar.gz
chmod 600 configs/*.json
docker compose up -d
docker compose exec aegis-api-mcp --version
```

Then verify the restored surface:

```bash
restored_key='<key the restored config declares>'
rotated_key='<key only the rotated config declared>'

# the restored key is authorized
curl -sS -o /dev/null -w '%{http_code}\n' --max-time 2 \
  -H "Authorization: Bearer ${restored_key}" \
  "http://127.0.0.1:8443/mcp/<prefix>/sse"
# 000 from --max-time is expected: the stream opened and stayed open

# the rotated key is refused
curl -sS -o /dev/null -w '%{http_code}\n' -X POST \
  -H "Authorization: Bearer ${rotated_key}" \
  "http://127.0.0.1:8443/mcp/<prefix>/message"
# 401
```

Hot reload is for edits while the process runs. A bulk replace (delete the file,
extract it again) is not guaranteed to be noticed: in the drill that exercises
this page the prefix disappeared when the file was deleted and did **not** return
when the backup was extracted, while the container stayed healthy and answered
`404`. Restarting the container is what makes the restored state authoritative.
If you must restore without a restart, touch each restored file and confirm the
prefix answers before you trust it.

## Drill

`scripts/backup-restore-drill.sh` proves the procedure against a real image with
local synthetic fixtures only. It:

1. starts a synthetic read-only upstream and the gateway with key A,
2. makes one permitted read-only tool call,
3. takes the archive, asserts it is mode `600`, and records the config hash,
4. rotates to key B and asserts key A is refused,
5. deletes the config, restores the archive, restarts the gateway, and asserts
   the config bytes match the backup hash, key B is refused and key A makes the
   read-only call again.

```bash
# against the image built from this checkout
scripts/backup-restore-drill.sh

# against a published image
AEGIS_DRILL_IMAGE=ghcr.io/nextgridit-team/aegis-api-mcp:sha-<commit> \
  scripts/backup-restore-drill.sh
```

The drill is deliberately not part of the pull-request workflow: it starts
containers and takes about a minute. Run it before a release and after changing
anything in this page, and record the result in the release record.
