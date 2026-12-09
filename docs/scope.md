# Scope, keys and rotation

Each config file is one authorization boundary: one prefix, one set of keys, one
set of exposed endpoints, one upstream. Nothing in a request can move a call to a
different prefix, a different upstream or an unlisted route.

## What a key can reach

- The key maps to exactly one `mcp_prefix`; the SSE endpoint for that prefix
  accepts that key and rejects every other configured key, even a valid one from
  another prefix.
- A tool name is bound to the config that declared it. Calling a tool through a
  prefix that did not declare it is refused, and the upstream is never contacted.
- The upstream origin comes from `base_url`. Path parameters are escaped as path
  segments, so a value that looks like `//host/path` stays inside the configured
  upstream.

## Redirects

An upstream that answers with a redirect is only followed when the target keeps
the same scheme and host as the configured `base_url`. A redirect to any other
origin is refused before the request is made, so configured credentials cannot be
replayed against a host that was never approved. Chains are capped at 3 hops.
Same-origin redirects are followed normally.

## Rotation and last known good

The gateway watches `configs/` and re-syncs on change.

- Editing a file and leaving it valid applies the new keys, tools and upstream.
  Removing a key is a rotation: the old key stops authenticating on the next sync.
- Editing a file into an invalid state keeps the last known good version of that
  file. The prefix keeps serving with its previous keys and tools, and the
  rejection is recorded (`config_rejected`) instead of the prefix silently
  disappearing.
- Deleting a file removes its prefix and its keys, as before.

That ordering matters during a rotation: write the new config, let it validate,
then retire the old key. A half-written file never takes the prefix down.

## Tests

`internal/mcp/scope_test.go` covers key isolation across two prefixes, refusal of
a tool from another prefix, revocation by rewrite, last-known-good on an invalid
file, and prefix removal on delete. `internal/api/redirect_test.go` covers
cross-origin refusal, same-origin following, and an absolute-URL path parameter
that must not escape the configured upstream.
