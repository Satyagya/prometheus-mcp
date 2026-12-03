// Package prom is a small, read-only client for the Prometheus HTTP API.
//
// It can only send GET requests, and only to the API paths listed in
// allowedPaths. Admin endpoints (delete series, snapshot, shutdown) are
// never reachable through it, whatever an AI model asks for.
package prom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// allowedPaths is the full list of Prometheus endpoints this client may call.
var allowedPaths = map[string]bool{
	"/api/v1/query":                 true,
	"/api/v1/query_range":           true,
	"/api/v1/label/__name__/values": true,
	"/api/v1/metadata":              true,
	"/api/v1/alerts":                true,
	"/api/v1/targets":               true,
	"/api/v1/status/buildinfo":      true,
}

// DefaultMaxBody caps how much of a response is read, so one huge query
// cannot exhaust memory or flood the model's context.
const DefaultMaxBody = 4 << 20 // 4 MiB

// Client talks to one Prometheus server.
type Client struct {
	base    *url.URL
	http    *http.Client
	token   string
	maxBody int64
}

// Options configure a Client. Zero values pick safe defaults.
type Options struct {
	// BearerToken is sent as "Authorization: Bearer <token>" when set.
	BearerToken string
	// Timeout for each request. Default 15s.
	Timeout time.Duration
	// MaxBody caps the bytes read per response. Default DefaultMaxBody.
	MaxBody int64
	// HTTPClient overrides the transport (tests). Its Timeout is replaced.
	HTTPClient *http.Client
}

// New returns a client for the Prometheus server at baseURL
// (for example http://localhost:9090).
func New(baseURL string, opts Options) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse prometheus url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("prometheus url must start with http:// or https://, got %q", baseURL)
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	hcCopy := *hc
	hcCopy.Timeout = timeout
	maxBody := opts.MaxBody
	if maxBody <= 0 {
		maxBody = DefaultMaxBody
	}
	return &Client{base: u, http: &hcCopy, token: opts.BearerToken, maxBody: maxBody}, nil
}

// apiResponse is the envelope every Prometheus API response uses.
type apiResponse struct {
	Status    string          `json:"status"`
	Data      json.RawMessage `json:"data"`
	ErrorType string          `json:"errorType"`
	Error     string          `json:"error"`
	Warnings  []string        `json:"warnings"`
}

// APIError is an error reported by Prometheus itself (bad PromQL, timeout).
type APIError struct {
	Type    string
	Message string
}

func (e *APIError) Error() string {
	if e.Type == "" {
		return "prometheus: " + e.Message
	}
	return fmt.Sprintf("prometheus %s: %s", e.Type, e.Message)
}

// ErrPathNotAllowed is returned for any path outside the read-only list.
var ErrPathNotAllowed = errors.New("path not allowed: this client is read-only")

// get calls a read-only endpoint and decodes its "data" field into out.
// It returns any warnings Prometheus attached.
func (c *Client) get(ctx context.Context, path string, params url.Values, out any) ([]string, error) {
	if !allowedPaths[path] {
		return nil, fmt.Errorf("%w: %s", ErrPathNotAllowed, path)
	}
	u := *c.base
	u.Path = c.base.Path + path
	u.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call prometheus: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read prometheus response: %w", err)
	}
	if int64(len(body)) > c.maxBody {
		return nil, fmt.Errorf("prometheus response is larger than %d bytes; narrow the query (add label filters or a shorter range)", c.maxBody)
	}

	var env apiResponse
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("prometheus returned HTTP %d and a body that is not JSON", resp.StatusCode)
	}
	if env.Status != "success" {
		msg := env.Error
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return env.Warnings, &APIError{Type: env.ErrorType, Message: msg}
	}
	if out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return env.Warnings, fmt.Errorf("decode prometheus data: %w", err)
		}
	}
	return env.Warnings, nil
}
