package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
)

type correlationContextKey struct{}

// correlationHeader lets a trusted client thread its own request id through the
// gateway so the audit line can be matched to the caller's logs.
const correlationHeader = "X-Correlation-ID"

const maxCorrelationIDLength = 64

// withCorrelationID stores an already-validated correlation id on the context.
func withCorrelationID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, correlationContextKey{}, id)
}

// correlationIDFromContext returns the correlation id for this call, generating
// one when the transport had none (stdio has no request headers).
func correlationIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(correlationContextKey{}).(string); ok && id != "" {
		return id
	}
	return newCorrelationID()
}

func newCorrelationID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "corr-unknown"
	}
	return hex.EncodeToString(buf[:])
}

// sanitizeCorrelationID keeps client-supplied ids that are short and made of
// safe characters, and drops anything else so a header cannot inject arbitrary
// text into the audit log.
func sanitizeCorrelationID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxCorrelationIDLength {
		return ""
	}
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.':
		default:
			return ""
		}
	}
	return raw
}
