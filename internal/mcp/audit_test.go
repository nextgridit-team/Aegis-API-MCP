package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"aegis-api-mcp/internal/audit"
)

const auditTestKey = "smoke-synthetic-key"

func newAuditTestServer(t *testing.T) (*AegisServer, *httptest.Server, string) {
	t.Helper()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"alpha","echo":"` + r.URL.RawQuery + `"}`))
	}))
	t.Cleanup(upstream.Close)

	configsDir := t.TempDir()
	cfg := `{
  "mcp_prefix": "synthetic",
  "base_url": "` + upstream.URL + `",
  "api_keys": ["` + auditTestKey + `"],
  "timeout_seconds": 5,
  "exposed_endpoints": [
    {
      "path": "/items/{item}",
      "method": "GET",
      "mcp_tool_name": "synthetic_read_item",
      "description": "Reads one synthetic item."
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(configsDir, "synthetic.json"), []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	logPath := filepath.Join(t.TempDir(), "audit.jsonl")
	logger, err := audit.NewWithFile(logPath)
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}

	server, err := NewAegisServer(configsDir, logger)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(server.Stop)

	return server, upstream, logPath
}

func readAuditRecords(t *testing.T, path string) []map[string]interface{} {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}

	var records []map[string]interface{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]interface{}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("parse audit record %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func TestToolAuditEntryIdentifiesCallAndOmitsCallerData(t *testing.T) {
	t.Parallel()

	server, upstream, logPath := newAuditTestServer(t)

	ctx := withAccessContext(context.Background(), auditTestKey, "synthetic")
	ctx = withCorrelationID(ctx, "corr-synthetic-1")

	handler := server.makeToolHandler("synthetic", "synthetic_read_item")
	var call mcp.CallToolRequest
	call.Params.Name = "synthetic_read_item"
	call.Params.Arguments = map[string]interface{}{
		"item":  "alpha",
		"query": map[string]interface{}{"access_token": "synthetic-secret-value"},
	}
	result, err := handler(ctx, call)
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool call reported an error: %v", result.Content)
	}

	records := readAuditRecords(t, logPath)
	if len(records) != 1 {
		t.Fatalf("expected exactly one audit record, got %d", len(records))
	}
	record := records[0]

	if record["decision"] != audit.DecisionAllowed {
		t.Fatalf("decision = %v, want %q", record["decision"], audit.DecisionAllowed)
	}
	if record["correlation_id"] != "corr-synthetic-1" {
		t.Fatalf("correlation_id = %v, want the supplied id", record["correlation_id"])
	}
	if record["principal"] != audit.PrincipalFingerprint(auditTestKey) {
		t.Fatalf("principal = %v, want the key fingerprint", record["principal"])
	}
	if record["route"] != "GET /items/{item}" {
		t.Fatalf("route = %v, want the configured template", record["route"])
	}
	if record["mcp_prefix"] != "synthetic" || record["tool_name"] != "synthetic_read_item" {
		t.Fatalf("unexpected identity fields: %v", record)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, forbidden := range []string{
		auditTestKey,
		"synthetic-secret-value",
		upstream.URL,
		"access_token",
		"alpha",
	} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("audit log leaked %q: %s", forbidden, raw)
		}
	}
}

func TestToolAuditEntryRecordsDeniedCalls(t *testing.T) {
	t.Parallel()

	server, _, logPath := newAuditTestServer(t)

	// A key bound to another prefix must not reach this one.
	ctx := withAccessContext(context.Background(), auditTestKey, "other")
	ctx = withCorrelationID(ctx, "corr-synthetic-2")

	handler := server.makeToolHandler("synthetic", "synthetic_read_item")
	var call mcp.CallToolRequest
	call.Params.Name = "synthetic_read_item"
	call.Params.Arguments = map[string]interface{}{"item": "alpha"}
	result, err := handler(ctx, call)
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected the cross-prefix call to be blocked")
	}

	records := readAuditRecords(t, logPath)
	if len(records) != 1 {
		t.Fatalf("expected exactly one audit record, got %d", len(records))
	}
	if records[0]["decision"] != audit.DecisionDenied {
		t.Fatalf("decision = %v, want %q", records[0]["decision"], audit.DecisionDenied)
	}
	if records[0]["reason"] != audit.ReasonTokenNotAuthorized {
		t.Fatalf("reason = %v, want %q", records[0]["reason"], audit.ReasonTokenNotAuthorized)
	}
}

func TestCorrelationIDRejectsHeaderInjection(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"corr-abc":              "corr-abc",
		"  padded  ":            "padded",
		"bad id with spaces":    "",
		"":                      "",
		strings.Repeat("a", 65): "",
	}
	for input, want := range cases {
		if got := sanitizeCorrelationID(input); got != want {
			t.Fatalf("sanitizeCorrelationID(%q) = %q, want %q", input, got, want)
		}
	}
}
