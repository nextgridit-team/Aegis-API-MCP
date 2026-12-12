package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aegis-api-mcp/internal/config"
)

func syntheticConfig(baseURL string, maxBytes int) *config.APIConfig {
	return &config.APIConfig{
		MCPPrefix:        "synthetic",
		BaseURL:          baseURL,
		TimeoutSeconds:   5,
		MaxResponseBytes: maxBytes,
		ExposedEndpoints: []config.EndpointConfig{{
			Path:        "/items/{item}",
			Method:      http.MethodGet,
			MCPToolName: "synthetic_read_item",
		}},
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

func TestExecuteTruncatesOversizedResponse(t *testing.T) {
	t.Parallel()

	const limit = 1024
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"padding":"` + strings.Repeat("a", 4096) + `"}`))
	}))
	defer server.Close()

	resp, err := Execute(context.Background(), Request{
		Config:    syntheticConfig(server.URL, limit),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "alpha"},
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(resp.Body) != limit {
		t.Fatalf("body length = %d, want %d", len(resp.Body), limit)
	}
	if !resp.Truncated {
		t.Fatal("response should be marked truncated")
	}
}

func TestExecuteKeepsSmallResponsesIntact(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"alpha"}`))
	}))
	defer server.Close()

	resp, err := Execute(context.Background(), Request{
		Config:    syntheticConfig(server.URL, 1024),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "alpha"},
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if resp.Truncated {
		t.Fatal("small response must not be marked truncated")
	}
	if string(resp.Body) != `{"id":"alpha"}` {
		t.Fatalf("body = %q", string(resp.Body))
	}
}

func TestExecuteHonorsCancellation(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := Execute(ctx, Request{
		Config:    syntheticConfig(server.URL, 1024),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "alpha"},
	})
	if err == nil {
		t.Fatal("expected a cancellation error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancellation was not honored promptly: %s", elapsed)
	}
	if got := ClassifyError(err); got != KindUpstreamTimeout {
		t.Fatalf("ClassifyError = %q, want %q", got, KindUpstreamTimeout)
	}
}

func TestClassifyErrorMarksArgumentFailures(t *testing.T) {
	t.Parallel()

	_, err := Execute(context.Background(), Request{
		Config:    syntheticConfig("http://127.0.0.1:1", 1024),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{},
	})
	if err == nil {
		t.Fatal("expected a missing path parameter error")
	}
	if got := ClassifyError(err); got != KindInvalidArguments {
		t.Fatalf("ClassifyError = %q, want %q", got, KindInvalidArguments)
	}
	if !strings.Contains(err.Error(), "item") {
		t.Fatalf("caller-facing error should describe the missing parameter: %v", err)
	}
}

func TestClassifyErrorMarksTransportFailures(t *testing.T) {
	t.Parallel()

	_, err := Execute(context.Background(), Request{
		Config:    syntheticConfig("http://127.0.0.1:1", 1024),
		Endpoint:  syntheticEndpoint(),
		Arguments: map[string]interface{}{"item": "alpha"},
	})
	if err == nil {
		t.Fatal("expected a transport error")
	}
	if got := ClassifyError(err); got == KindInvalidArguments {
		t.Fatalf("transport failure misclassified as %q", got)
	}
}
