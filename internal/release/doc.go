// Package release holds assertions about the shipped deployment artifacts.
//
// The files under test are the operator-facing deployment surface, not Go code:
// if a future change widens the default network exposure, drops a runtime
// hardening flag, or ships a cleartext LAN example, these tests fail before the
// change can be released.
package release
