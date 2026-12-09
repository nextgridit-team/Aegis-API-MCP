package mcp

// Transport names accepted in AEGIS_TRANSPORT. They are exported so release
// assertions can compare the shipped compatibility matrix with what the build
// actually starts; the values are the operator-facing spellings, not internal
// labels.
const (
	TransportStdio = "stdio"
	TransportSSE   = "sse"
)

// SSE endpoint suffixes mounted under /<base path>/<prefix>/. The release
// matrix documents these paths, and the assertion test compares both sides.
const (
	SSEEndpointSuffix     = "sse"
	MessageEndpointSuffix = "message"
)

// SupportedTransports returns the transports startServer accepts, in the order
// the compatibility matrix presents them.
func SupportedTransports() []string {
	return []string{TransportStdio, TransportSSE}
}
