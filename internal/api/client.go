package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"aegis-api-mcp/internal/config"
)

var blockedUserHeaders = map[string]struct{}{
	"authorization":     {},
	"content-length":    {},
	"host":              {},
	"transfer-encoding": {},
}

// maxUpstreamRedirects bounds a redirect chain. A redirect is only followed when
// it stays on the configured upstream origin: the configured upstream is the
// approved target, so a response that points anywhere else is refused rather
// than silently followed with the configured credentials.
const maxUpstreamRedirects = 3

// upstreamOrigin returns scheme://host for a URL, or "" when it cannot be parsed.
func upstreamOrigin(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
}

// newHTTPClient builds the single client used for upstream calls. Redirects are
// constrained to the configured origin and the chain is bounded.
func newHTTPClient(cfg *config.APIConfig) *http.Client {
	approvedOrigin := upstreamOrigin(cfg.BaseURL)

	return &http.Client{
		Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: cfg.AllowInsecureTLS,
			},
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxUpstreamRedirects {
				return fmt.Errorf("upstream redirect chain exceeds %d hops", maxUpstreamRedirects)
			}
			if origin := upstreamOrigin(req.URL.String()); origin != approvedOrigin {
				return fmt.Errorf(
					"upstream redirect to %q refused: only the configured upstream %q may be contacted",
					origin,
					approvedOrigin,
				)
			}
			return nil
		},
	}
}

type Request struct {
	Config    *config.APIConfig
	Endpoint  *config.EndpointConfig
	Arguments map[string]interface{}
}

type Response struct {
	StatusCode int
	Status     string
	Header     http.Header
	Body       []byte
	URL        string
	Truncated  bool
}

// ErrorKind is the closed set of failure classes that can reach the audit log.
type ErrorKind string

const (
	KindInvalidArguments    ErrorKind = "invalid_arguments"
	KindUpstreamTimeout     ErrorKind = "upstream_timeout"
	KindUpstreamUnavailable ErrorKind = "upstream_unavailable"
	KindUpstreamError       ErrorKind = "upstream_error"
)

// ArgumentError marks a failure caused by the caller's arguments. The wrapped
// text may quote values the caller supplied, so it is returned to the caller but
// never written to the audit log.
type ArgumentError struct{ Err error }

func (e *ArgumentError) Error() string { return e.Err.Error() }
func (e *ArgumentError) Unwrap() error { return e.Err }

func argumentErrorf(format string, args ...interface{}) error {
	return &ArgumentError{Err: fmt.Errorf(format, args...)}
}

// ClassifyError maps a failure to an audit reason code. It never returns text
// derived from URLs, query values or upstream error strings.
func ClassifyError(err error) ErrorKind {
	if err == nil {
		return ""
	}
	var argErr *ArgumentError
	if errors.As(err, &argErr) {
		return KindInvalidArguments
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return KindUpstreamTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return KindUpstreamTimeout
		}
		return KindUpstreamUnavailable
	}
	return KindUpstreamError
}

func Execute(ctx context.Context, req Request) (*Response, error) {
	if req.Config == nil {
		return nil, fmt.Errorf("config is required")
	}
	if req.Endpoint == nil {
		return nil, fmt.Errorf("endpoint is required")
	}

	requestURL, err := buildRequestURL(req.Config, req.Endpoint, req.Arguments)
	if err != nil {
		return nil, err
	}

	bodyReader, contentType, err := buildRequestBody(req.Arguments)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, req.Endpoint.Method, requestURL, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("create upstream request: %w", err)
	}

	for key, value := range req.Config.DefaultHeaders {
		httpReq.Header.Set(key, value)
	}

	extraHeaders, err := mapArgument(req.Arguments, "headers")
	if err != nil {
		return nil, err
	}
	for key, value := range extraHeaders {
		lowerKey := strings.ToLower(strings.TrimSpace(key))
		if _, blocked := blockedUserHeaders[lowerKey]; blocked {
			return nil, argumentErrorf("headers.%s cannot override protected header %q", key, key)
		}
		httpReq.Header.Set(strings.TrimSpace(key), stringifyScalar(value))
	}

	if contentType != "" && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", contentType)
	}

	if err := applyAuth(httpReq, req.Config.Auth); err != nil {
		return nil, err
	}

	client := newHTTPClient(req.Config)

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("upstream request failed: %w", err)
	}
	defer resp.Body.Close()

	maxBytes := req.Config.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = config.DefaultMaxResponseBytes
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("read upstream response body: %w", ctxErr)
		}
		return nil, fmt.Errorf("read upstream response body: %w", err)
	}

	truncated := false
	if len(body) > maxBytes {
		body = body[:maxBytes]
		truncated = true
	}

	return &Response{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Header:     resp.Header.Clone(),
		Body:       body,
		URL:        resp.Request.URL.String(),
		Truncated:  truncated,
	}, nil
}

func buildRequestURL(cfg *config.APIConfig, endpoint *config.EndpointConfig, arguments map[string]interface{}) (string, error) {
	path := endpoint.Path
	for _, pathParam := range endpoint.PathParams {
		rawValue, ok := arguments[pathParam]
		if !ok {
			return "", argumentErrorf("missing required path parameter %q", pathParam)
		}
		path = strings.ReplaceAll(path, "{"+pathParam+"}", url.PathEscape(stringifyScalar(rawValue)))
	}

	fullURL := cfg.BaseURL + path
	parsedURL, err := url.Parse(fullURL)
	if err != nil {
		return "", fmt.Errorf("build upstream URL: %w", err)
	}

	queryArgument, err := mapArgument(arguments, "query")
	if err != nil {
		return "", err
	}
	query := parsedURL.Query()
	for key, rawValue := range queryArgument {
		if rawValue == nil {
			continue
		}
		switch typed := rawValue.(type) {
		case []interface{}:
			for _, item := range typed {
				query.Add(key, stringifyScalar(item))
			}
		default:
			query.Set(key, stringifyScalar(rawValue))
		}
	}
	parsedURL.RawQuery = query.Encode()

	return parsedURL.String(), nil
}

func buildRequestBody(arguments map[string]interface{}) (io.Reader, string, error) {
	bodyValue, hasBody := arguments["body"]
	rawJSONValue, hasRawJSON := arguments["body_raw_json"]
	if hasBody && hasRawJSON {
		return nil, "", argumentErrorf("provide either body or body_raw_json, not both")
	}

	if hasBody {
		data, err := json.Marshal(bodyValue)
		if err != nil {
			return nil, "", argumentErrorf("marshal body: %w", err)
		}
		return bytes.NewReader(data), "application/json", nil
	}

	if hasRawJSON {
		rawJSON, ok := rawJSONValue.(string)
		if !ok {
			return nil, "", argumentErrorf("body_raw_json must be a string")
		}
		rawJSON = strings.TrimSpace(rawJSON)
		if rawJSON == "" {
			return nil, "", nil
		}
		if !json.Valid([]byte(rawJSON)) {
			return nil, "", argumentErrorf("body_raw_json must contain valid JSON")
		}
		return strings.NewReader(rawJSON), "application/json", nil
	}

	return nil, "", nil
}

func applyAuth(req *http.Request, auth config.AuthConfig) error {
	switch auth.Type {
	case "":
		return nil
	case config.AuthTypeBearer:
		req.Header.Set("Authorization", "Bearer "+auth.Token)
	case config.AuthTypeBasic:
		req.SetBasicAuth(auth.Username, auth.Password)
	case config.AuthTypeHeader:
		req.Header.Set(auth.HeaderName, auth.Value)
	case config.AuthTypeQuery:
		query := req.URL.Query()
		query.Set(auth.QueryName, auth.Value)
		req.URL.RawQuery = query.Encode()
	default:
		return fmt.Errorf("unsupported auth type %q", auth.Type)
	}
	return nil
}

func mapArgument(arguments map[string]interface{}, key string) (map[string]interface{}, error) {
	rawValue, ok := arguments[key]
	if !ok || rawValue == nil {
		return map[string]interface{}{}, nil
	}

	typed, ok := rawValue.(map[string]interface{})
	if !ok {
		return nil, argumentErrorf("%s must be an object", key)
	}

	return typed, nil
}

func stringifyScalar(value interface{}) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}
