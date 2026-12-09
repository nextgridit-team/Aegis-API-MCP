package release

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	mcplib "github.com/mark3labs/mcp-go/mcp"

	"aegis-api-mcp/internal/mcp"
)

// matrixTable is one markdown table from docs/compatibility.md, keyed by the
// heading it appears under. Cells keep their inline code markers stripped so
// the assertions compare the documented values, not formatting.
type matrixTable struct {
	header []string
	rows   [][]string
}

func parseCompatibilityDoc(t *testing.T) map[string]matrixTable {
	t.Helper()

	path := filepath.Join("..", "..", "docs", "compatibility.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	tables := map[string]matrixTable{}
	section := ""
	var current *matrixTable

	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			section = strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			tables[section] = matrixTable{}
			current = nil
			continue
		}
		if !strings.HasPrefix(trimmed, "|") {
			current = nil
			continue
		}

		cells := splitRow(trimmed)
		if isSeparatorRow(cells) {
			continue
		}

		table := tables[section]
		if current == nil {
			table.header = cells
			tables[section] = table
			current = &matrixTable{header: cells}
			continue
		}
		table.rows = append(table.rows, cells)
		tables[section] = table
	}

	if len(tables) == 0 {
		t.Fatal("docs/compatibility.md has no tables; the release matrix is missing")
	}
	return tables
}

func splitRow(line string) []string {
	parts := strings.Split(strings.Trim(line, "|"), "|")
	cells := make([]string, 0, len(parts))
	for _, part := range parts {
		cell := strings.TrimSpace(part)
		cell = strings.Trim(cell, "`")
		cells = append(cells, strings.TrimSpace(cell))
	}
	return cells
}

var separatorCell = regexp.MustCompile(`^:?-{3,}:?$`)

func isSeparatorRow(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		if !separatorCell.MatchString(cell) {
			return false
		}
	}
	return true
}

func columnIndex(t *testing.T, table matrixTable, name string) int {
	t.Helper()

	for i, cell := range table.header {
		if cell == name {
			return i
		}
	}
	t.Fatalf("table has no %q column; header is %v", name, table.header)
	return -1
}

func TestCompatibilityMatrixMatchesSupportedTransports(t *testing.T) {
	t.Parallel()

	tables := parseCompatibilityDoc(t)
	table, ok := tables["Transports"]
	if !ok {
		t.Fatal("docs/compatibility.md has no Transports table")
	}

	nameCol := columnIndex(t, table, "AEGIS_TRANSPORT")
	statusCol := columnIndex(t, table, "Status")

	var documented []string
	unsupported := map[string]bool{}
	for _, row := range table.rows {
		name := row[nameCol]
		status := strings.ToLower(row[statusCol])
		switch status {
		case "supported":
			documented = append(documented, name)
		case "not supported":
			unsupported[name] = true
		default:
			t.Fatalf("transport %q has status %q; expected supported or not supported", name, row[statusCol])
		}
	}

	supported := mcp.SupportedTransports()
	if strings.Join(documented, ",") != strings.Join(supported, ",") {
		t.Fatalf("documented transports %v do not match the build %v", documented, supported)
	}
	for _, name := range supported {
		if unsupported[name] {
			t.Fatalf("transport %q is listed as both supported and not supported", name)
		}
	}
}

func TestCompatibilityMatrixMatchesTheProtocolRevision(t *testing.T) {
	t.Parallel()

	tables := parseCompatibilityDoc(t)
	table, ok := tables["MCP protocol"]
	if !ok {
		t.Fatal("docs/compatibility.md has no MCP protocol table")
	}

	valueCol := columnIndex(t, table, "Value")
	var revision string
	for _, row := range table.rows {
		if row[0] == "Protocol revision" {
			revision = row[valueCol]
		}
	}
	if revision == "" {
		t.Fatal("MCP protocol table does not declare a Protocol revision")
	}

	if revision != mcplib.LATEST_PROTOCOL_VERSION {
		t.Fatalf("documented revision %q does not match the pinned library's %q; update the matrix and verify a client against the new revision",
			revision, mcplib.LATEST_PROTOCOL_VERSION)
	}
}

func TestCompatibilityMatrixDocumentsTheMountedEndpoints(t *testing.T) {
	t.Parallel()

	tables := parseCompatibilityDoc(t)
	table, ok := tables["HTTP endpoints (`sse`)"]
	if !ok {
		t.Fatal("docs/compatibility.md has no HTTP endpoints (`sse`) table")
	}

	endpointCol := columnIndex(t, table, "Endpoint")
	methodCol := columnIndex(t, table, "Method")

	got := map[string]string{}
	for _, row := range table.rows {
		path := row[endpointCol]
		path = strings.SplitN(path, "?", 2)[0]
		segments := strings.Split(strings.Trim(path, "/"), "/")
		got[segments[len(segments)-1]] = row[methodCol]
	}

	if len(got) != 2 {
		t.Fatalf("expected exactly two SSE endpoints, documented %v", got)
	}
	if method, ok := got[mcp.SSEEndpointSuffix]; !ok || method != "GET" {
		t.Fatalf("expected GET /.../%s, documented %v", mcp.SSEEndpointSuffix, got)
	}
	if method, ok := got[mcp.MessageEndpointSuffix]; !ok || method != "POST" {
		t.Fatalf("expected POST /.../%s, documented %v", mcp.MessageEndpointSuffix, got)
	}
}

func TestCompatibilityMatrixMatchesPublishedPlatforms(t *testing.T) {
	t.Parallel()

	tables := parseCompatibilityDoc(t)
	table, ok := tables["Platforms"]
	if !ok {
		t.Fatal("docs/compatibility.md has no Platforms table")
	}

	var documented []string
	for _, row := range table.rows {
		if strings.ToLower(row[1]) != "published" {
			t.Fatalf("platform %q is documented as %q; this release publishes every listed platform", row[0], row[1])
		}
		documented = append(documented, row[0])
	}

	published := workflowPlatforms(t)
	if strings.Join(documented, ",") != strings.Join(published, ",") {
		t.Fatalf("documented platforms %v do not match the workflow's %v", documented, published)
	}
}

// workflowPlatforms reads the platform list from the publish job so the matrix
// cannot claim a platform the release workflow does not build.
func workflowPlatforms(t *testing.T) []string {
	t.Helper()

	path := filepath.Join("..", "..", ".github", "workflows", "docker-publish.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var matches []string
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "platforms:") {
			matches = append(matches, strings.TrimSpace(strings.TrimPrefix(trimmed, "platforms:")))
		}
	}
	if len(matches) != 1 {
		t.Fatalf("expected exactly one platforms entry in the publish workflow, found %v", matches)
	}

	var platforms []string
	for _, platform := range strings.Split(matches[0], ",") {
		platforms = append(platforms, strings.TrimSpace(platform))
	}
	return platforms
}
