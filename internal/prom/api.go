package prom

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// Sample is one (time, value) pair. Prometheus sends values as strings
// so that NaN and +Inf survive JSON; we keep them as strings too.
type Sample struct {
	Time  time.Time
	Value string
}

// UnmarshalJSON reads Prometheus' [<unix seconds>, "<value>"] pair.
func (s *Sample) UnmarshalJSON(b []byte) error {
	var raw [2]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("sample: %w", err)
	}
	var ts float64
	if err := json.Unmarshal(raw[0], &ts); err != nil {
		return fmt.Errorf("sample time: %w", err)
	}
	if err := json.Unmarshal(raw[1], &s.Value); err != nil {
		return fmt.Errorf("sample value: %w", err)
	}
	sec := int64(ts)
	s.Time = time.Unix(sec, int64((ts-float64(sec))*1e9)).UTC()
	return nil
}

// Float returns the value as a float64 (NaN and Inf included).
func (s Sample) Float() (float64, error) { return strconv.ParseFloat(s.Value, 64) }

// Series is one labelled time series in a query result.
type Series struct {
	Metric map[string]string `json:"metric"`
	Value  *Sample           `json:"value,omitempty"`  // instant vector
	Values []Sample          `json:"values,omitempty"` // range matrix
}

// QueryResult is the decoded "data" of a query or query_range call.
type QueryResult struct {
	ResultType string `json:"resultType"` // vector, matrix, scalar or string
	Series     []Series
	Scalar     *Sample // for scalar and string results
	Warnings   []string
}

func (r *QueryResult) UnmarshalJSON(b []byte) error {
	var raw struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	r.ResultType = raw.ResultType
	switch raw.ResultType {
	case "vector", "matrix":
		return json.Unmarshal(raw.Result, &r.Series)
	case "scalar", "string":
		r.Scalar = &Sample{}
		return json.Unmarshal(raw.Result, r.Scalar)
	default:
		return fmt.Errorf("unknown result type %q", raw.ResultType)
	}
}

func formatTime(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixNano())/1e9, 'f', -1, 64)
}

// Query runs an instant PromQL query. A zero ts means "now" on the server.
func (c *Client) Query(ctx context.Context, query string, ts time.Time) (*QueryResult, error) {
	p := url.Values{"query": {query}}
	if !ts.IsZero() {
		p.Set("time", formatTime(ts))
	}
	var r QueryResult
	w, err := c.get(ctx, "/api/v1/query", p, &r)
	r.Warnings = w
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// QueryRange runs a PromQL query over [start, end] at the given step.
func (c *Client) QueryRange(ctx context.Context, query string, start, end time.Time, step time.Duration) (*QueryResult, error) {
	p := url.Values{
		"query": {query},
		"start": {formatTime(start)},
		"end":   {formatTime(end)},
		"step":  {strconv.FormatFloat(step.Seconds(), 'f', -1, 64)},
	}
	var r QueryResult
	w, err := c.get(ctx, "/api/v1/query_range", p, &r)
	r.Warnings = w
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// MetricNames lists every metric name the server knows.
func (c *Client) MetricNames(ctx context.Context) ([]string, error) {
	var names []string
	_, err := c.get(ctx, "/api/v1/label/__name__/values", nil, &names)
	return names, err
}

// MetricMeta is the type, help text and unit of a metric.
type MetricMeta struct {
	Type string `json:"type"`
	Help string `json:"help"`
	Unit string `json:"unit"`
}

// Metadata returns metadata for one metric, or for all metrics when
// metric is empty (capped at limit metrics when limit > 0).
func (c *Client) Metadata(ctx context.Context, metric string, limit int) (map[string][]MetricMeta, error) {
	p := url.Values{}
	if metric != "" {
		p.Set("metric", metric)
	}
	if limit > 0 {
		p.Set("limit", strconv.Itoa(limit))
	}
	out := map[string][]MetricMeta{}
	_, err := c.get(ctx, "/api/v1/metadata", p, &out)
	return out, err
}

// Alert is one active alert (pending or firing).
type Alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	State       string            `json:"state"`
	ActiveAt    time.Time         `json:"activeAt"`
	Value       string            `json:"value"`
}

// Alerts lists the alerts Prometheus currently evaluates as pending or firing.
func (c *Client) Alerts(ctx context.Context) ([]Alert, error) {
	var data struct {
		Alerts []Alert `json:"alerts"`
	}
	_, err := c.get(ctx, "/api/v1/alerts", nil, &data)
	return data.Alerts, err
}

// Target is one active scrape target.
type Target struct {
	Labels             map[string]string `json:"labels"`
	ScrapePool         string            `json:"scrapePool"`
	ScrapeURL          string            `json:"scrapeUrl"`
	Health             string            `json:"health"` // up, down, unknown
	LastError          string            `json:"lastError"`
	LastScrape         time.Time         `json:"lastScrape"`
	LastScrapeDuration float64           `json:"lastScrapeDuration"`
}

// Targets lists the active scrape targets and their health.
func (c *Client) Targets(ctx context.Context) ([]Target, error) {
	var data struct {
		ActiveTargets []Target `json:"activeTargets"`
	}
	_, err := c.get(ctx, "/api/v1/targets", url.Values{"state": {"active"}}, &data)
	return data.ActiveTargets, err
}

// BuildInfo returns the server's version, used as a startup health check.
func (c *Client) BuildInfo(ctx context.Context) (version string, err error) {
	var data struct {
		Version string `json:"version"`
	}
	_, err = c.get(ctx, "/api/v1/status/buildinfo", nil, &data)
	return data.Version, err
}
