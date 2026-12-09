package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"aegis-api-mcp/internal/audit"
)

type scopeFixture struct {
	server *AegisServer
	dir    string
	hitsA  *int32
	hitsB  *int32
}

func writeScopeConfig(t *testing.T, dir, file, prefix, key, toolName, baseURL string) {
	t.Helper()

	cfg := `{
  "mcp_prefix": "` + prefix + `",
  "base_url": "` + baseURL + `",
  "api_keys": ["` + key + `"],
  "timeout_seconds": 5,
  "exposed_endpoints": [
    {
      "path": "/` + prefix + `/{id}",
      "method": "GET",
      "mcp_tool_name": "` + toolName + `",
      "description": "Synthetic read for ` + prefix + `."
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, file), []byte(cfg), 0o600); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
}

func newScopeFixture(t *testing.T) *scopeFixture {
	t.Helper()

	var hitsA, hitsB int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		_, _ = w.Write([]byte(`{"upstream":"a"}`))
	}))
	t.Cleanup(upstreamA.Close)
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		_, _ = w.Write([]byte(`{"upstream":"b"}`))
	}))
	t.Cleanup(upstreamB.Close)

	dir := t.TempDir()
	writeScopeConfig(t, dir, "alpha.json", "alpha", "key-alpha", "alpha_read", upstreamA.URL)
	writeScopeConfig(t, dir, "beta.json", "beta", "key-beta", "beta_read", upstreamB.URL)

	logger, err := audit.NewWithFile(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}

	server, err := NewAegisServer(dir, logger)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(server.Stop)

	return &scopeFixture{server: server, dir: dir, hitsA: &hitsA, hitsB: &hitsB}
}

func callTool(t *testing.T, srv *AegisServer, prefix, toolName, key string) *mcp.CallToolResult {
	t.Helper()

	ctx := withAccessContext(context.Background(), key, prefix)
	handler := srv.makeToolHandler(prefix, toolName)

	var call mcp.CallToolRequest
	call.Params.Name = toolName
	call.Params.Arguments = map[string]interface{}{"id": "1"}

	result, err := handler(ctx, call)
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	return result
}

func TestPrefixesAreKeyedIndependently(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)

	if result := callTool(t, f.server, "alpha", "alpha_read", "key-alpha"); result.IsError {
		t.Fatalf("alpha key should reach alpha: %v", result.Content)
	}
	if got := atomic.LoadInt32(f.hitsA); got != 1 {
		t.Fatalf("upstream A hits = %d, want 1", got)
	}
	if got := atomic.LoadInt32(f.hitsB); got != 0 {
		t.Fatalf("upstream B hits = %d, want 0", got)
	}

	// The beta key belongs to another prefix and must not be authorized for
	// alpha at the transport, where the token is mapped to its own prefix.
	req := httptest.NewRequest(http.MethodGet, "/mcp/alpha/sse", nil)
	req.Header.Set("Authorization", "Bearer key-beta")
	if _, err := f.server.authenticatedContextForRequest(req, "alpha"); err == nil {
		t.Fatal("the beta key must not be authorized for alpha")
	}
	if got := atomic.LoadInt32(f.hitsA); got != 1 {
		t.Fatalf("denied call still reached upstream A (%d hits)", got)
	}

	// And the beta key still reaches its own prefix.
	if result := callTool(t, f.server, "beta", "beta_read", "key-beta"); result.IsError {
		t.Fatalf("beta key should reach beta: %v", result.Content)
	}
	if got := atomic.LoadInt32(f.hitsB); got != 1 {
		t.Fatalf("upstream B hits = %d, want 1", got)
	}
}

func TestUnknownToolCannotReachTheUpstream(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)

	result := callTool(t, f.server, "alpha", "beta_read", "key-alpha")
	if !result.IsError {
		t.Fatal("a tool from another prefix must not be callable through alpha")
	}
	if got := atomic.LoadInt32(f.hitsA) + atomic.LoadInt32(f.hitsB); got != 0 {
		t.Fatalf("an undeclared tool reached an upstream (%d hits)", got)
	}
}

func TestRevokedKeyLosesAccess(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)

	request := func(key string) (*http.Request, error) {
		req := httptest.NewRequest(http.MethodGet, "/mcp/alpha/sse", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		return req, nil
	}

	req, _ := request("key-alpha")
	if _, err := f.server.authenticatedContextForRequest(req, "alpha"); err != nil {
		t.Fatalf("current key should be authorized: %v", err)
	}

	// Rotate the key by rewriting the config and re-syncing, as the file watcher
	// would.
	writeScopeConfig(t, f.dir, "alpha.json", "alpha", "key-alpha-rotated", "alpha_read", "http://127.0.0.1:1")
	if err := f.server.syncConfigs(); err != nil {
		t.Fatalf("sync after rotation: %v", err)
	}

	revoked, _ := request("key-alpha")
	if _, err := f.server.authenticatedContextForRequest(revoked, "alpha"); err == nil {
		t.Fatal("the revoked key must no longer be authorized")
	}

	rotated, _ := request("key-alpha-rotated")
	if _, err := f.server.authenticatedContextForRequest(rotated, "alpha"); err != nil {
		t.Fatalf("the rotated key should be authorized: %v", err)
	}
}

func TestInvalidConfigKeepsLastKnownGood(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)

	if err := os.WriteFile(filepath.Join(f.dir, "alpha.json"), []byte(`{"mcp_prefix":`), 0o600); err != nil {
		t.Fatalf("write broken config: %v", err)
	}
	if err := f.server.syncConfigs(); err != nil {
		t.Fatalf("a broken file must not fail the sync: %v", err)
	}

	f.server.mu.RLock()
	_, present := f.server.configs["alpha"]
	f.server.mu.RUnlock()
	if !present {
		t.Fatal("the prefix disappeared when its file became invalid")
	}

	if _, ok := f.server.aliasForAPIKey("key-alpha"); !ok {
		t.Fatal("the last known good key stopped working")
	}

	// A later valid edit is picked up normally.
	writeScopeConfig(t, f.dir, "alpha.json", "alpha", "key-alpha-v2", "alpha_read", "http://127.0.0.1:1")
	if err := f.server.syncConfigs(); err != nil {
		t.Fatalf("sync after repair: %v", err)
	}
	if _, ok := f.server.aliasForAPIKey("key-alpha"); ok {
		t.Fatal("the old key should be gone after a valid edit")
	}
	if _, ok := f.server.aliasForAPIKey("key-alpha-v2"); !ok {
		t.Fatal("the new key should be active after a valid edit")
	}
}

func TestDeletedConfigRemovesPrefix(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)

	if err := os.Remove(filepath.Join(f.dir, "beta.json")); err != nil {
		t.Fatalf("remove config: %v", err)
	}
	if err := f.server.syncConfigs(); err != nil {
		t.Fatalf("sync after delete: %v", err)
	}

	if _, ok := f.server.aliasForAPIKey("key-beta"); ok {
		t.Fatal("a deleted config must remove its key")
	}
	if _, ok := f.server.aliasForAPIKey("key-alpha"); !ok {
		t.Fatal("the untouched config must keep working")
	}
}
