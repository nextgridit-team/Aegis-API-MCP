package release

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These assertions keep the release mechanics honest: the image must carry the
// commit stamp the release check compares against, the workflow must run that
// check on a tag, and every release record must be complete enough for
// scripts/verify-release.sh to compare it with the registry.

var (
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	tagName     = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*$`)
)

func readRepoFile(t *testing.T, name string) string {
	t.Helper()

	path := filepath.Join("..", "..", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestDockerfileStampsTheCommitVersion(t *testing.T) {
	t.Parallel()

	dockerfile := readRepoFile(t, "Dockerfile")

	if !strings.Contains(dockerfile, "ARG VERSION=") {
		t.Fatal("Dockerfile does not declare a VERSION build argument; the image cannot report its release identity")
	}
	if !strings.Contains(dockerfile, "-X aegis-api-mcp/internal/buildinfo.Version=${VERSION}") {
		t.Fatal("Dockerfile does not stamp buildinfo.Version; --version would report the development marker")
	}
}

func TestWorkflowPublishesWithTheCommitVersion(t *testing.T) {
	t.Parallel()

	workflow := readRepoFile(t, ".github/workflows/docker-publish.yml")

	if !strings.Contains(workflow, "VERSION=sha-${{ github.sha }}") {
		t.Fatal("publish job does not pass VERSION=sha-<commit>; the image identity would not match the tag commit")
	}
	if !strings.Contains(workflow, "release-verify:") {
		t.Fatal("workflow has no release-verify job; a tag push would publish without checking the release")
	}
	if !strings.Contains(workflow, "scripts/verify-release.sh artifacts") {
		t.Fatal("release-verify does not run scripts/verify-release.sh in artifacts mode")
	}
}

// A tag push must serve the bytes that were tested. Rebuilding on a tag replaces
// sha-<commit> with a different digest, because the container build is not
// reproducible, which silently swaps the tested image for an untested one and
// invalidates the digest a release record names.
func TestWorkflowPromotesTheTestedImageOnATag(t *testing.T) {
	t.Parallel()

	workflow := readRepoFile(t, ".github/workflows/docker-publish.yml")

	if !strings.Contains(workflow, "docker buildx imagetools create --tag") {
		t.Fatal("the tag path does not promote the published commit image; a rebuild would replace sha-<commit> with an untested digest")
	}
	if !strings.Contains(workflow, "if: github.ref_type == 'tag'") {
		t.Fatal("no step is gated to tag pushes; the promotion cannot run on a release")
	}
	if strings.Count(workflow, "if: github.ref_type != 'tag'") < 2 {
		t.Fatal("the build-and-push steps are not skipped on a tag push; the tag would rebuild the commit image")
	}
	if !strings.Contains(workflow, `test "$after" = "$before"`) {
		t.Fatal("the promotion does not assert that sha-<commit> kept its digest")
	}
}

func TestReleaseRecordsAreComplete(t *testing.T) {
	t.Parallel()

	dir := filepath.Join("..", "..", "docs", "releases")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".md") || name == "README.md" {
			continue
		}

		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		record := parseReleaseRecord(string(data))

		if record["Status"] != "qualified" {
			t.Fatalf("%s: Status is %q; a record is only added when the release is qualified", name, record["Status"])
		}

		tag := strings.TrimSuffix(name, ".md")
		if !tagName.MatchString(tag) {
			t.Fatalf("%s: file name is not a usable tag name", name)
		}
		if record["Tag"] != tag {
			t.Fatalf("%s: Tag is %q, expected %q", name, record["Tag"], tag)
		}
		if !fullCommit.MatchString(record["Tested"]) {
			t.Fatalf("%s: Tested is %q, expected a full 40-character commit", name, record["Tested"])
		}
		if !imageDigest.MatchString(record["Digest"]) {
			t.Fatalf("%s: Digest is %q, expected sha256:<64 hex>", name, record["Digest"])
		}

		for _, heading := range []string{"Compatibility", "Upgrade", "Rollback"} {
			if !strings.Contains(string(data), "\n## "+heading+"\n") {
				t.Fatalf("%s: missing the '## %s' section", name, heading)
			}
		}
	}
}

// parseReleaseRecord reads the leading `Key: value` lines of a record. Parsing
// stops at the first heading or blank-line-separated body text, so a later
// example line cannot be mistaken for a field.
func parseReleaseRecord(data string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(data, "\n") {
		if strings.HasPrefix(line, "#") {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" || strings.ContainsAny(key, " \t") {
			continue
		}
		fields[key] = strings.TrimSpace(value)
	}
	return fields
}
