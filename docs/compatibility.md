# Compatibility

What this release supports for clients, transports and platforms. Every table
below is asserted by `internal/release/compatibility_test.go` against the build
and the container workflow, so a change that is not reflected here fails CI
instead of drifting into a release note.

## MCP protocol

| Field | Value |
| --- | --- |
| Protocol revision | `2024-11-05` |
| Negotiation | The server answers `initialize` with the revision above regardless of what the client requests, because the pinned MCP library does not negotiate versions. A client that requires a newer revision cannot be supported by this release. |

The revision is the value of `LATEST_PROTOCOL_VERSION` in the pinned
`github.com/mark3labs/mcp-go` dependency. Upgrading that dependency changes the
advertised revision, and the assertion test fails until this table and the tests
covering the new revision are updated.

## Transports

| Transport | `AEGIS_TRANSPORT` | Status | Notes |
| --- | --- | --- | --- |
| stdio | `stdio` | supported | Default when `AEGIS_TRANSPORT` is unset. One process per client, newline-delimited JSON-RPC on stdin/stdout. No network listener and therefore no MCP bearer auth. |
| HTTP+SSE | `sse` | supported | The 2024-11-05 HTTP+SSE shape: `GET .../sse` opens the event stream, `POST .../message?sessionId=...` delivers requests. This is the shipped Compose deployment. |
| Streamable HTTP | `streamable-http` | not supported | Introduced in the 2025-03-26 revision. The pinned library (mcp-go v0.18.0) does not implement it, so this release has no streamable-HTTP endpoint. Use `sse`. |

An unknown `AEGIS_TRANSPORT` exits non-zero and names the supported values.

## HTTP endpoints (`sse`)

| Endpoint | Method | Notes |
| --- | --- | --- |
| `/mcp/<prefix>/sse` | GET | Opens the SSE stream for one configured prefix. Requires `Authorization: Bearer <api key from that prefix>`. |
| `/mcp/<prefix>/message?sessionId=<id>` | POST | Delivers one JSON-RPC message into an existing session. The session ID comes from the `endpoint` event on the stream and is bound to the prefix and key that opened it. |

`/mcp` is the default `AEGIS_SSE_BASE_PATH`; a different base path moves both
endpoints together. A request for any other path, method or prefix is answered
`404` before authentication.

## Platforms

| Platform | Status |
| --- | --- |
| linux/amd64 | published |
| linux/arm64 | published |

Both platforms are built and pushed by the single `publish` job, so the tags
below resolve to a multi-architecture manifest list rather than one image.

## Configuration schema

The supported configuration schema is the JSON document described in
[config.md](config.md). There is no schema version field: a config file that
parses and validates under this release keeps loading under any later build that
still validates it, and a file that this release rejects is never accepted by a
release that documents the same limits.

## Release artifacts

| Tag | Produced by | Meaning |
| --- | --- | --- |
| `sha-<full commit>` | every build of `main` and of a release tag | Identifies exactly one commit. Use this for pinning and rollback. |
| `latest` | builds of `main` | Moves forward with `main`; not reproducible. |
| release tag (for example `1.1`) | a tag push matching the workflow | The qualified release. Its release notes record the tested commit and image digests. |

See [releases.md](releases.md) for the release record format and the tag check,
and [deployment.md](deployment.md) for install, upgrade and rollback.