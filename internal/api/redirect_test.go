package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"aegis-api-mcp/internal/config"
)

func redirectConfig(baseURL string) *config.APIConfig {
	return &config.APIConfig{
		MCPPrefix:      "synthetic",
		BaseURL:        baseURL,
		TimeoutSeconds: 5,
		ExposedEndpoints: []config.EndpointConfig{{
			Path:        "/items/{item}",
			Method:      http.MethodGet,
			MCPToolName: "synthetic_read_item",
			PathParams:  []string{"item"},
		}},
	}
}

func TestExecuteRefusesCrossOriginRedirect(t *testing.T) {
	t.Parallel()

	var foreignHits int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&foreignHits, 1)
		_, _ = w.Write([]byte(`{"secret":"should-not-be-reached"}`))
	}))
	defer foreign.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+"/items/alpha", http.StatusFound)
	}))
	defer upstream.Close()

	_, err := Execute(context.Background(), Request{
		Config:    redirectConfig(upstream.URL),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "alpha"},
	})
	if err == nil {
		t.Fatal("expected a cross-origin redirect to be refused")
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Fatalf("error should explain the refusal: %v", err)
	}
	if hits := atomic.LoadInt32(&foreignHits); hits != 0 {
		t.Fatalf("the foreign origin was contacted %d times", hits)
	}
}

func TestExecuteFollowsSameOriginRedirect(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/items/alpha" {
			http.Redirect(w, r, "/items/beta", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"beta"}`))
	}))
	defer upstream.Close()

	resp, err := Execute(context.Background(), Request{
		Config:    redirectConfig(upstream.URL),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "alpha"},
	})
	if err != nil {
		t.Fatalf("same-origin redirect should be followed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(resp.Body), "beta") {
		t.Fatalf("unexpected body: %s", resp.Body)
	}
}

func TestExecuteRejectsAbsoluteURLInPathParameter(t *testing.T) {
	t.Parallel()

	var foreignHits int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&foreignHits, 1)
	}))
	defer foreign.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	// A path parameter that looks like an absolute URL must stay a path segment
	// of the configured upstream, never become the request target.
	_, err := Execute(context.Background(), Request{
		Config:    redirectConfig(upstream.URL),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "//" + strings.TrimPrefix(foreign.URL, "http://") + "/steal"},
	})
	if err != nil {
		// An error is also acceptable: the point is that the foreign host is
		// never contacted.
		t.Logf("request rejected: %v", err)
	}
	if hits := atomic.LoadInt32(&foreignHits); hits != 0 {
		t.Fatalf("path parameter escaped the configured upstream (%d foreign hits)", hits)
	}
}

func syntheticEndpoint() *config.EndpointConfig {
	return &config.EndpointConfig{
		Path:        "/items/{item}",
		Method:      http.MethodGet,
		MCPToolName: "synthetic_read_item",
		PathParams:  []string{"item"},
	}
}
