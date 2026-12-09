package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// Decision values recorded in every entry. They form a closed set so that an
// operator can alert on them and so that free-form text never has to carry the
// outcome.
const (
	DecisionAllowed       = "allowed"
	DecisionDenied        = "denied"
	DecisionFailed        = "failed"
	DecisionUpstreamError = "upstream_error"
)

// Reason codes. These are deliberately coarse: they describe why a decision was
// made without quoting URLs, query values, upstream error strings or bodies.
const (
	ReasonNone                = ""
	ReasonTokenNotAuthorized  = "token_not_authorized"
	ReasonPrefixRemoved       = "prefix_removed"
	ReasonToolRemoved         = "tool_removed"
	ReasonInvalidArguments    = "invalid_arguments"
	ReasonUpstreamTimeout     = "upstream_timeout"
	ReasonUpstreamUnavailable = "upstream_unavailable"
	ReasonUpstreamStatus      = "upstream_status"
	ReasonConfigSync          = "config_sync"
)

// Entry is one audit record. It intentionally has no field for request URLs,
// query strings, response bodies or free-form upstream errors: those carry
// credentials and private data. The configured route template and a short
// principal fingerprint are what identifies a call.
type Entry struct {
	Timestamp     string `json:"timestamp"`
	CorrelationID string `json:"correlation_id,omitempty"`
	Principal     string `json:"principal,omitempty"`
	MCPPrefix     string `json:"mcp_prefix,omitempty"`
	ToolName      string `json:"tool_name,omitempty"`
	Route         string `json:"route,omitempty"`
	Decision      string `json:"decision"`
	Reason        string `json:"reason,omitempty"`
	StatusCode    int    `json:"status_code,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
}

type Logger struct {
	mu  sync.Mutex
	out *os.File
}

func New() *Logger {
	return &Logger{out: os.Stderr}
}

func NewWithFile(path string) (*Logger, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit: open log file %s: %w", path, err)
	}
	return &Logger{out: f}, nil
}

func (l *Logger) Log(e Entry) {
	e.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)

	data, err := json.Marshal(e)
	if err != nil {
		l.mu.Lock()
		fmt.Fprintf(l.out, `{"timestamp":%q,"decision":"failed","reason":"marshal_failed"}`+"\n", e.Timestamp)
		l.mu.Unlock()
		return
	}

	l.mu.Lock()
	fmt.Fprintln(l.out, string(data))
	l.mu.Unlock()
}

func (l *Logger) System(action, decision, reason string) {
	l.Log(Entry{
		MCPPrefix:  "aegis-system",
		ToolName:   action,
		Decision:   decision,
		Reason:     reason,
		DurationMs: 0,
	})
}

// PrincipalFingerprint returns a stable, non-reversible label for a bearer key.
// The same key always maps to the same label, so operators can follow one
// principal across entries without the log ever containing the key itself.
func PrincipalFingerprint(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("aegis-principal\x00" + token))
	return "key-" + hex.EncodeToString(sum[:])[:12]
}
