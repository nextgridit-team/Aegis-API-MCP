# Audit output

Every tool decision writes one JSON object per line to stderr (or the audit file
when the logger is constructed with one). The record is deliberately small: it is
designed to answer "who called what, was it allowed, how did it end" without
copying caller data into a log that operators, backups and log shippers all read.

## Fields

| Field | Meaning |
| --- | --- |
| `timestamp` | UTC, RFC3339Nano |
| `correlation_id` | Client-supplied `X-Correlation-ID` when it is short and safe, otherwise a random 16-hex id per call |
| `principal` | Stable fingerprint of the bearer key (`key-` + 12 hex chars). The key itself never appears |
| `mcp_prefix` | The configured API prefix that served the call |
| `tool_name` | The MCP tool that was invoked |
| `route` | The configured route template, e.g. `GET /items/{item}` |
| `decision` | `allowed`, `denied`, `failed` or `upstream_error` |
| `reason` | Coarse code: `token_not_authorized`, `prefix_removed`, `tool_removed`, `invalid_arguments`, `upstream_timeout`, `upstream_unavailable`, `upstream_status`, `config_sync` |
| `status_code` | Upstream HTTP status when the exchange produced one |
| `duration_ms` | Wall time for the call |

Example:

```json
{"timestamp":"2026-12-09T01:02:31.414615611Z","correlation_id":"corr-e2e-4713","principal":"key-832b1c8d2897","mcp_prefix":"synthetic","tool_name":"synthetic_read_item","route":"GET /items/{item}","decision":"allowed","status_code":200,"duration_ms":0}
```

## What is never written

- The bearer key, any configured upstream credential, or any header value.
- Request URLs, resolved path values or query strings. Only the configured
  route template is recorded.
- Upstream response bodies, even truncated previews. The body goes to the
  caller, not to the log.
- Upstream error strings. Failures are reduced to the reason codes above, so a
  URL embedded in a Go transport error cannot reach the log.

Errors returned to the caller are unchanged: an authorized agent still gets the
detail it needs to fix its request. The separation is between what the caller
sees and what is persisted.

## Correlation ids

For SSE, send `X-Correlation-ID` with the stream request. Ids must be 1-64
characters of `A-Z a-z 0-9 . _ -`; anything else is ignored and the gateway
generates its own. Every tool call in that session carries the same id, so a
caller's own request logs can be joined to the gateway's audit lines.

For stdio there is no request header, so each call gets a generated id.

## Verification

`internal/audit` and `internal/mcp` tests assert the shape: an allowlisted field
set, a stable principal fingerprint, a route template rather than a URL, and that
a synthetic key, a synthetic query secret, the upstream URL and the item id never
appear in the log file.
