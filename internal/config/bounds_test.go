package config

import "testing"

func baseConfig() *APIConfig {
	return &APIConfig{
		MCPPrefix: "synthetic",
		BaseURL:   "http://127.0.0.1:9099",
		APIKeys:   []string{"smoke-synthetic-key"},
		ExposedEndpoints: []EndpointConfig{{
			Path:        "/items/{item}",
			Method:      "GET",
			MCPToolName: "synthetic_read_item",
		}},
	}
}

func TestValidateAppliesDefaultMaxResponseBytes(t *testing.T) {
	t.Parallel()

	cfg := baseConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.MaxResponseBytes != DefaultMaxResponseBytes {
		t.Fatalf("MaxResponseBytes = %d, want default %d", cfg.MaxResponseBytes, DefaultMaxResponseBytes)
	}
}

func TestValidateKeepsExplicitMaxResponseBytes(t *testing.T) {
	t.Parallel()

	cfg := baseConfig()
	cfg.MaxResponseBytes = 2048
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if cfg.MaxResponseBytes != 2048 {
		t.Fatalf("MaxResponseBytes = %d, want 2048", cfg.MaxResponseBytes)
	}
}

func TestValidateRejectsNegativeMaxResponseBytes(t *testing.T) {
	t.Parallel()

	cfg := baseConfig()
	cfg.MaxResponseBytes = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected negative max_response_bytes to be rejected")
	}
}

func TestValidateRejectsMaxResponseBytesAboveCeiling(t *testing.T) {
	t.Parallel()

	cfg := baseConfig()
	cfg.MaxResponseBytes = MaxResponseBytesLimit + 1
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected max_response_bytes above the ceiling to be rejected")
	}
}
