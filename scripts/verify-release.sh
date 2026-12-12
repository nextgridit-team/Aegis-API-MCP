#!/usr/bin/env bash
# Repeatable release check for one tag.
#
#   scripts/verify-release.sh [artifacts|record] <tag>
#
# artifacts  (used by the tag-push job) verifies what exists the moment a tag is
#            published: the tag is on the release branch, the published manifest
#            list covers both platforms, :<tag> and :sha-<commit> resolve to the
#            same digest, and the image reports the commit it was built from.
#
# record     (default) does everything above and then checks the release record:
#            docs/releases/<tag>.md exists on the checkout, names the tag, the
#            tested commit and the digest the registry serves, and is marked
#            qualified. It also runs the clean-install smoke against the tag
#            image unless AEGIS_RELEASE_SMOKE=skip.
#
# Everything here reads public registry metadata and local synthetic fixtures.
# No request is made to anything but the container registry and the local image.
#
# Requires: git, curl, jq, docker.
set -euo pipefail

mode="record"
case "${1:-}" in
  artifacts|record)
    mode="$1"
    shift
    ;;
esac

print_usage() {
  printf 'usage: %s [artifacts|record] <tag>\n' "$0" >&2
}

tag="${1:-}"
if [ -z "$tag" ]; then
  print_usage
  exit 2
fi

image="${AEGIS_IMAGE:-ghcr.io/nextgridit-team/aegis-api-mcp}"
repo="${image#ghcr.io/}"
release_branch="${RELEASE_BRANCH:-origin/main}"
expected_platforms="${AEGIS_RELEASE_PLATFORMS:-linux/amd64 linux/arm64}"

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}

pass() {
  printf 'ok: %s\n' "$*"
}

command -v git >/dev/null || fail "git is required"
command -v curl >/dev/null || fail "curl is required"
command -v jq >/dev/null || fail "jq is required"
command -v docker >/dev/null || fail "docker is required"

# --- tag identity -----------------------------------------------------------

commit="$(git rev-parse -q --verify "refs/tags/${tag}^{commit}")" ||
  fail "tag ${tag} does not exist locally; git fetch --tags first"
pass "tag ${tag} is commit ${commit}"

git rev-parse -q --verify "${release_branch}" >/dev/null ||
  fail "release branch ${release_branch} is not present; fetch it first"
git merge-base --is-ancestor "${commit}" "${release_branch}" ||
  fail "tag commit ${commit} is not an ancestor of ${release_branch}; a release must come from the release branch"
pass "tag commit is on ${release_branch}"

# --- registry ---------------------------------------------------------------

token="$(curl -fsSL "https://ghcr.io/token?scope=repository:${repo}:pull&service=ghcr.io" | jq -r .token)"
[ -n "${token}" ] && [ "${token}" != "null" ] || fail "could not obtain an anonymous pull token for ${repo}"

manifest_accept='application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json'

digest_of() {
  curl -fsS -o /dev/null -D - \
    -H "Authorization: Bearer ${token}" \
    -H "Accept: ${manifest_accept}" \
    "https://ghcr.io/v2/${repo}/manifests/$1" 2>/dev/null |
    tr -d '\r' |
    awk -F': ' 'tolower($1) == "docker-content-digest" { print $2; exit }' ||
    true
}

index_of() {
  curl -fsSL \
    -H "Authorization: Bearer ${token}" \
    -H "Accept: ${manifest_accept}" \
    "https://ghcr.io/v2/${repo}/manifests/$1"
}

tag_digest="$(digest_of "${tag}")"
[ -n "${tag_digest}" ] || fail "registry does not serve ${image}:${tag}"
pass "registry serves ${image}:${tag} as ${tag_digest}"

sha_digest="$(digest_of "sha-${commit}")"
[ -n "${sha_digest}" ] || fail "registry does not serve ${image}:sha-${commit}"
[ "${tag_digest}" = "${sha_digest}" ] ||
  fail ":${tag} is ${tag_digest} but :sha-${commit} is ${sha_digest}"
pass ":${tag} and :sha-${commit} are the same image"

platforms="$(index_of "${tag}" | jq -r '.manifests[]? | select(.platform.os != null and .platform.os != "unknown") | "\(.platform.os)/\(.platform.architecture)"' | sort | tr '\n' ' ')"
[ -n "${platforms}" ] || fail "${image}:${tag} is not a multi-platform manifest list"
for platform in ${expected_platforms}; do
  case " ${platforms} " in
    *" ${platform} "*) ;;
    *) fail "${image}:${tag} does not publish ${platform}; it has: ${platforms}" ;;
  esac
done
pass "manifest list covers ${platforms% }"

# --- image identity ---------------------------------------------------------

reported="$(docker run --rm "${image}:${tag}" --version 2>/dev/null | tail -1 || true)"
[ "${reported}" = "Aegis-API-MCP sha-${commit}" ] ||
  fail "image reports '${reported}', expected 'Aegis-API-MCP sha-${commit}' (built without the version stamp?)"
pass "image reports ${reported}"

if [ "${mode}" = "artifacts" ]; then
  printf '\nartifact checks passed for %s\n' "${tag}"
  exit 0
fi

# --- release record ---------------------------------------------------------

notes="docs/releases/${tag}.md"
[ -f "${notes}" ] || fail "missing release record ${notes}; the tag is published but not qualified"

field() {
  sed -n "s/^$1:[[:space:]]*//p" "${notes}" | head -1
}

status="$(field Status)"
[ "${status}" = "qualified" ] || fail "${notes} marks the release as '${status:-<missing>}', not 'qualified'"

recorded_tag="$(field Tag)"
[ "${recorded_tag}" = "${tag}" ] || fail "${notes} records tag '${recorded_tag}', expected '${tag}'"

tested="$(field Tested)"
[ "${tested}" = "${commit}" ] || fail "${notes} records tested commit '${tested}', expected '${commit}'"

recorded_digest="$(field Digest)"
[ "${recorded_digest}" = "${tag_digest}" ] ||
  fail "${notes} records digest '${recorded_digest}', registry serves '${tag_digest}'"

for heading in "Compatibility" "Upgrade" "Rollback"; do
  grep -q "^## ${heading}" "${notes}" || fail "${notes} has no '## ${heading}' section"
done
pass "release record ${notes} matches the published image"

if [ "${AEGIS_RELEASE_SMOKE:-run}" != "skip" ]; then
  AEGIS_SMOKE_IMAGE="${image}:${tag}" bash "$(dirname "${BASH_SOURCE[0]}")/smoke-local.sh"
  pass "clean-install smoke passed on ${image}:${tag}"
fi

printf '\nrelease checks passed for %s\n' "${tag}"
