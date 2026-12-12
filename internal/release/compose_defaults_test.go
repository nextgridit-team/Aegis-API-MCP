package release

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type composeFile struct {
	Services map[string]composeService `yaml:"services"`
}

type composeService struct {
	Environment map[string]string `yaml:"environment"`
	Ports       []string          `yaml:"ports"`
	Volumes     []composeVolume   `yaml:"volumes"`
	CapDrop     []string          `yaml:"cap_drop"`
	SecurityOpt []string          `yaml:"security_opt"`
	ReadOnly    bool              `yaml:"read_only"`
}

type composeVolume struct {
	Type     string `yaml:"type"`
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only"`
}

const serviceName = "aegis-api-mcp"

func loadCompose(t *testing.T, name string) composeService {
	t.Helper()

	path := filepath.Join("..", "..", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var parsed composeFile
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	svc, ok := parsed.Services[serviceName]
	if !ok {
		t.Fatalf("%s does not define the %q service", name, serviceName)
	}
	if len(svc.Ports) == 0 {
		t.Fatalf("%s publishes no ports; the SSE transport would be unreachable", name)
	}
	return svc
}

// expandDefault resolves the Compose interpolation forms used in this repo and
// reports whether an operator-supplied value is required. Only the forms the
// repository actually uses are supported, so an unfamiliar syntax fails loudly.
func expandDefault(t *testing.T, expression string) (value string, required bool) {
	t.Helper()

	if !strings.Contains(expression, "${") {
		return expression, false
	}
	if !strings.HasPrefix(expression, "${") || !strings.HasSuffix(expression, "}") {
		t.Fatalf("unsupported interpolation %q: mixed literal and variable text", expression)
	}

	inner := strings.TrimSuffix(strings.TrimPrefix(expression, "${"), "}")
	switch {
	case strings.Contains(inner, ":-"):
		parts := strings.SplitN(inner, ":-", 2)
		return parts[1], false
	case strings.Contains(inner, ":?"):
		return "", true
	default:
		t.Fatalf("unsupported interpolation %q: expected a :- default or a :? requirement", expression)
		return "", false
	}
}

func hostPort(t *testing.T, mapping string) (host, published, container string) {
	t.Helper()

	parts := splitOutsideBraces(mapping)
	if len(parts) != 3 {
		t.Fatalf("port mapping %q is not host:published:container", mapping)
	}
	host, _ = expandDefault(t, parts[0])
	published, _ = expandDefault(t, parts[1])
	container, _ = expandDefault(t, parts[2])
	return host, published, container
}

// splitOutsideBraces splits a Compose port mapping on the colons that separate
// its three fields. Colons inside ${...} interpolation belong to the expression.
func splitOutsideBraces(value string) []string {
	var (
		parts []string
		depth int
		start int
	)
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 {
				parts = append(parts, value[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, value[start:])
}

func TestDefaultComposeBindsCleartextToLoopbackOnly(t *testing.T) {
	t.Parallel()

	svc := loadCompose(t, "docker-compose.yml")

	if len(svc.Ports) != 1 {
		t.Fatalf("default deployment must publish exactly one port, got %v", svc.Ports)
	}

	host, published, container := hostPort(t, svc.Ports[0])
	if host != "127.0.0.1" && host != "::1" {
		t.Fatalf("default publish address must be loopback, got %q", host)
	}
	if published != container {
		t.Fatalf("host and container ports must match, got %q and %q", published, container)
	}
	if published != "8443" {
		t.Fatalf("default published port must be 8443, got %q", published)
	}

	if got := svc.Environment["AEGIS_SSE_DISABLE_TLS"]; got != "true" {
		t.Fatalf("default deployment must be cleartext-only on loopback, got AEGIS_SSE_DISABLE_TLS=%q", got)
	}

	baseURL, required := expandDefault(t, svc.Environment["AEGIS_SSE_BASE_URL"])
	if required {
		t.Fatalf("default deployment must work without operator input, got %q", baseURL)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		t.Fatalf("default AEGIS_SSE_BASE_URL %q is not a usable URL: %v", baseURL, err)
	}
	if parsed.Scheme != "http" {
		t.Fatalf("cleartext default must advertise http, got %q", parsed.Scheme)
	}
	if ip := net.ParseIP(parsed.Hostname()); ip == nil || !ip.IsLoopback() {
		t.Fatalf("default AEGIS_SSE_BASE_URL must point at loopback, got %q", parsed.Hostname())
	}
}

func TestDefaultComposeHardensTheRuntime(t *testing.T) {
	t.Parallel()

	svc := loadCompose(t, "docker-compose.yml")

	if !svc.ReadOnly {
		t.Fatal("default deployment must mount the root filesystem read-only")
	}
	if !contains(svc.CapDrop, "ALL") {
		t.Fatalf("default deployment must drop all capabilities, got %v", svc.CapDrop)
	}
	if !contains(svc.SecurityOpt, "no-new-privileges:true") {
		t.Fatalf("default deployment must set no-new-privileges, got %v", svc.SecurityOpt)
	}

	configs := volumeFor(svc, "/configs")
	if configs == nil {
		t.Fatal("default deployment must mount ./configs at /configs")
	}
	if !configs.ReadOnly {
		t.Fatal("runtime configuration must be mounted read-only")
	}
	if configs.Source != "./configs" {
		t.Fatalf("runtime configuration must come from ./configs, got %q", configs.Source)
	}
	if volumeFor(svc, "/certs") != nil {
		t.Fatal("default deployment must not mount certificates it does not use")
	}
}

func TestTLSCoverrideIsTheOnlySupportedLANPath(t *testing.T) {
	t.Parallel()

	svc := loadCompose(t, "docker-compose.tls.yml")

	if got := svc.Environment["AEGIS_SSE_DISABLE_TLS"]; got != "false" {
		t.Fatalf("LAN override must enable TLS, got AEGIS_SSE_DISABLE_TLS=%q", got)
	}
	if got := svc.Environment["AEGIS_SSE_TLS_CERT_FILE"]; got != "/certs/tls.crt" {
		t.Fatalf("LAN override must read the certificate from /certs/tls.crt, got %q", got)
	}
	if got := svc.Environment["AEGIS_SSE_TLS_KEY_FILE"]; got != "/certs/tls.key" {
		t.Fatalf("LAN override must read the key from /certs/tls.key, got %q", got)
	}

	baseURL, required := expandDefault(t, svc.Environment["AEGIS_SSE_BASE_URL"])
	if !required {
		t.Fatalf("LAN override must require an explicit https base URL, got %q", baseURL)
	}

	certs := volumeFor(svc, "/certs")
	if certs == nil {
		t.Fatal("LAN override must mount the certificate directory")
	}
	if !certs.ReadOnly {
		t.Fatal("certificates must be mounted read-only")
	}
	if configs := volumeFor(svc, "/configs"); configs == nil || !configs.ReadOnly {
		t.Fatal("LAN override must keep the configuration mount read-only")
	}

	if len(svc.Ports) != 1 {
		t.Fatalf("LAN override must publish exactly one port, got %v", svc.Ports)
	}
	if _, _, container := hostPort(t, svc.Ports[0]); container == "" {
		t.Fatalf("LAN override port mapping %q has no container port", svc.Ports[0])
	}
}

func volumeFor(svc composeService, target string) *composeVolume {
	for i := range svc.Volumes {
		if svc.Volumes[i].Target == target {
			return &svc.Volumes[i]
		}
	}
	return nil
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
