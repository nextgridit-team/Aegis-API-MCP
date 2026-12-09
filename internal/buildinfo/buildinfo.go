// Package buildinfo carries the release identity of the binary.
//
// The container build stamps Version with the commit the image was built from
// (`-ldflags "-X aegis-api-mcp/internal/buildinfo.Version=sha-<commit>"`). A
// plain `go build` keeps the development marker, so a binary that was never part
// of a release cannot claim to be one.
package buildinfo

// Name is reported to MCP clients as serverInfo.name and used in the banner.
const Name = "Aegis-API-MCP"

// Version is the release identity. It is set at build time; do not hard-code a
// release here.
var Version = "0.0.0-dev"

// Summary is the single line the release check compares against the image.
func Summary() string {
	return Name + " " + Version
}
