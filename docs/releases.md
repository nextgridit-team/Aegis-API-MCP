# Releases

A release is three things that must agree: a tag on the release branch, the
commit-stamped container images published for that commit, and a record in
`docs/releases/<tag>.md` that names both and states the verification result. A
tag without a record is published but not qualified; a record that disagrees
with the registry is a failed release.

## Version identity

Every image is stamped with the commit it was built from, not with the tag name:

```bash
$ docker run --rm ghcr.io/nextgridit-team/aegis-api-mcp:1.1 --version
Aegis-API-MCP sha-<full commit>
```

A `go build` without the stamp reports `0.0.0-dev`, so a locally built binary
cannot be mistaken for a release. The same identity is what MCP clients see as
`serverInfo.version` and what `scripts/verify-release.sh` compares against the
tag's commit.

## Order of operations

1. Merge the qualified change to `main`. The container workflow publishes
   `sha-<commit>` and asserts the packaged protocol and the clean-install smoke.
2. Write `docs/releases/<tag>.md` from the template below, using the digest of
   `sha-<commit>` and merge it. That is the digest the release will serve: the
   tag push promotes that image, it does not rebuild it.
3. Create the tag on the commit that was tested, and push it:

   ```bash
   git tag 1.1 <full commit>
   git push origin 1.1
   ```

4. The tag push runs the `publish` job, which copies the manifest list from
   `sha-<commit>` to `<tag>` and asserts that `sha-<commit>` was not rebuilt,
   and then the `release-verify` job, which re-checks the published manifests,
   the platform list and the image identity
   (`scripts/verify-release.sh artifacts <tag>`).
5. Run the full check, which also compares the record with the registry and runs
   the clean-install smoke:

   ```bash
   scripts/verify-release.sh record 1.1
   ```

6. Only after that check passes is the tag a supported release. Report the
   recorded digest and the check output on the release tracker.

If the digest in the record does not match the registry, do not delete the tag
and re-push it silently: either the record is wrong (fix the record in a commit
and re-run the check — the tag and images are unchanged) or the published image
is not the one that was tested (the release failed; say so).

## Record template

`docs/releases/<tag>.md` is parsed by `internal/release/releases_test.go` and by
`scripts/verify-release.sh`. The leading key/value lines are required and must be
exact; the sections below them are required too.

```markdown
Status: qualified
Tag: 1.1
Tested: <full 40-character commit>
Digest: sha256:<64 hex characters>

## Compatibility

Which transports, protocol revision and platforms this release was verified
against, linking [compatibility.md](../compatibility.md).

## Upgrade

The upgrade that was performed, from which image digest, on what host, and the
result.

## Rollback

The previous image that was restored, the command used, and the result.

## Notes

What changed in this release, in operator terms.
```

`Status:` is `qualified` only once the checks have run. A record that exists but
is not yet qualified is honest evidence that the tag is published and not yet
released.

## Automated checks

The container workflow runs on every pull request and on every push to `main`:
`go vet`, race tests, the packaged stdio handshake, the transport rejection, the
rendered Compose assertions and the clean-install smoke. The `release-verify`
job runs on tag pushes and needs the `publish` job to succeed first.

`scripts/verify-release.sh` is the repeatable check. It reads only public
registry metadata plus the local image:

| Check | `artifacts` | `record` |
| --- | --- | --- |
| tag exists, commit is on the release branch | yes | yes |
| `:tag` and `:sha-<commit>` resolve to the same digest | yes | yes |
| manifest list covers `linux/amd64` and `linux/arm64` | yes | yes |
| image reports `Aegis-API-MCP sha-<commit>` | yes | yes |
| `docs/releases/<tag>.md` names tag, commit, digest and is qualified | no | yes |
| clean-install smoke on the tag image | no | yes, unless `AEGIS_RELEASE_SMOKE=skip` |

## Upgrade and rollback drill

The `Upgrade` and `Rollback` sections of a record are evidence, not a plan.
`scripts/upgrade-rollback-drill.sh <previous-image> <candidate-image>` produces
them on one host, with both images pinned by digest: it starts the shipped
Compose deployment on the previous image, asserts one permitted read-only call
against a local synthetic upstream, re-runs `docker compose up -d` with the
candidate image, and then rolls back. Each step asserts the reported image
identity, that the mounted `./configs` is byte-identical, that the configured key
is accepted and an unconfigured key is rejected. It makes no external request.

Quote its host, both digests and its result in the record. An upgrade or
rollback that has not been run on a host cannot be recorded as qualified.

## Tags that predate this process

`1.0` points at the initial gateway commit, before the container workflow, the
release checks and the deployment fixes existed. It has no published image and no
record, so it is a source tag, not a supported release. The first qualified
release is the next tag (for example `1.1`).
