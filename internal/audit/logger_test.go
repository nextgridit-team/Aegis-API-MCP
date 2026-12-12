package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogWritesOnlyAllowlistedFields(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.jsonl")
	logger, err := NewWithFile(path)
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}

	token := "smoke-synthetic-key"
	logger.Log(Entry{
		CorrelationID: "corr-1",
		Principal:     PrincipalFingerprint(token),
		MCPPrefix:     "synthetic",
		ToolName:      "synthetic_read_item",
		Route:         "GET /items/{item}",
		Decision:      DecisionAllowed,
		StatusCode:    200,
		DurationMs:    3,
	})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}

	var record map[string]interface{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &record); err != nil {
		t.Fatalf("parse audit record: %v", err)
	}

	allowedKeys := map[string]bool{
		"timestamp":      true,
		"correlation_id": true,
		"principal":      true,
		"mcp_prefix":     true,
		"tool_name":      true,
		"route":          true,
		"decision":       true,
		"reason":         true,
		"status_code":    true,
		"duration_ms":    true,
	}
	for key := range record {
		if !allowedKeys[key] {
			t.Fatalf("audit record contains unexpected field %q", key)
		}
	}

	if record["decision"] != DecisionAllowed {
		t.Fatalf("decision = %v, want %q", record["decision"], DecisionAllowed)
	}
	if record["route"] != "GET /items/{item}" {
		t.Fatalf("route = %v, want the configured template", record["route"])
	}

	body := string(data)
	if strings.Contains(body, token) {
		t.Fatalf("audit log contains the bearer token: %s", body)
	}
	for _, forbidden := range []string{"http://", "https://", "Bearer"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("audit log contains %q: %s", forbidden, body)
		}
	}
}

func TestPrincipalFingerprintIsStableAndOpaque(t *testing.T) {
	t.Parallel()

	token := "smoke-synthetic-key"
	first := PrincipalFingerprint(token)
	second := PrincipalFingerprint(token)

	if first != second {
		t.Fatalf("fingerprint is not stable: %q vs %q", first, second)
	}
	if first == PrincipalFingerprint(token+"x") {
		t.Fatal("different keys must have different fingerprints")
	}
	if strings.Contains(first, token) {
		t.Fatalf("fingerprint leaks the key: %q", first)
	}
	if PrincipalFingerprint("") != "" {
		t.Fatal("an empty token must have no principal fingerprint")
	}
}
