// Package server exposes a read-only Prometheus client as MCP tools.
package server

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/satyagya/prometheus-mcp/internal/prom"
)

// Limits keep tool results small enough for a model's context window.
type Limits struct {
	MaxSeries    int // series returned by query and query_range
	MaxPoints    int // points per series in query_range
	MaxListItems int // names, alerts, targets
	MaxRange     time.Duration
	DefaultRange time.Duration
}

// DefaultLimits are sensible for chat use.
var DefaultLimits = Limits{
	MaxSeries:    50,
	MaxPoints:    120,
	MaxListItems: 200,
	MaxRange:     31 * 24 * time.Hour,
	DefaultRange: time.Hour,
}

// Prometheus is the subset of *prom.Client the tools need (an interface so
// tests can swap it, though the shipped tests use a fake HTTP server).
type Prometheus interface {
	Query(ctx context.Context, q string, ts time.Time) (*prom.QueryResult, error)
	QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) (*prom.QueryResult, error)
	MetricNames(ctx context.Context) ([]string, error)
	Metadata(ctx context.Context, metric string, limit int) (map[string][]prom.MetricMeta, error)
	Alerts(ctx context.Context) ([]prom.Alert, error)
	Targets(ctx context.Context) ([]prom.Target, error)
}

// Version is set at build time with -ldflags.
var Version = "dev"

type tools struct {
	p      Prometheus
	limits Limits
	now    func() time.Time
}

// New builds an MCP server with every tool registered.
func New(p Prometheus, limits Limits) *mcp.Server {
	return newWithClock(p, limits, time.Now)
}

func newWithClock(p Prometheus, limits Limits, now func() time.Time) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "prometheus-mcp", Version: Version}, &mcp.ServerOptions{
		Instructions: "Read-only access to one Prometheus server. Start with list_targets or list_alerts " +
			"to see what is wrong, use list_metrics and metric_metadata to find metric names, " +
			"then query (now) or query_range (a trend). Keep PromQL narrow with label filters.",
	})
	t := &tools{p: p, limits: limits, now: now}
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "query",
		Description: "Run an instant PromQL query and return the current value of each matching series. Example: sum by (job) (rate(http_requests_total[5m])).",
		Annotations: ro,
	}, t.query)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "query_range",
		Description: "Run a PromQL query over a time range. Returns min, max, average and last value per series, plus downsampled points. Default range: the last hour.",
		Annotations: ro,
	}, t.queryRange)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_metrics",
		Description: "List metric names, optionally only those containing a substring (case-insensitive). Use it to find the right metric before querying.",
		Annotations: ro,
	}, t.listMetrics)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "metric_metadata",
		Description: "Show the type (counter, gauge, histogram, summary), help text and unit of a metric, so you know whether to wrap it in rate().",
		Annotations: ro,
	}, t.metricMetadata)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_alerts",
		Description: "List alerts that are pending or firing right now, with labels, annotations and since when.",
		Annotations: ro,
	}, t.listAlerts)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_targets",
		Description: "List scrape targets and their health (up, down, unknown), with the last scrape error. The fastest way to see what Prometheus cannot reach.",
		Annotations: ro,
	}, t.listTargets)
	return s
}

func ptr[T any](v T) *T { return &v }

// ---------- query ----------

type QueryIn struct {
	Query     string `json:"query" jsonschema:"PromQL expression"`
	Time      string `json:"time,omitempty" jsonschema:"evaluation time: RFC 3339, Unix seconds, now, or relative like -1h. Default now"`
	MaxSeries int    `json:"max_series,omitempty" jsonschema:"cap on series returned (default 50)"`
}

type SeriesValue struct {
	Labels map[string]string `json:"labels"`
	Value  string            `json:"value"`
	Time   time.Time         `json:"time"`
}

type QueryOut struct {
	ResultType  string        `json:"result_type"`
	Series      []SeriesValue `json:"series,omitempty"`
	Scalar      string        `json:"scalar,omitempty"`
	TotalSeries int           `json:"total_series"`
	Truncated   bool          `json:"truncated"`
	Warnings    []string      `json:"warnings,omitempty"`
}

func (t *tools) query(ctx context.Context, _ *mcp.CallToolRequest, in QueryIn) (*mcp.CallToolResult, QueryOut, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, QueryOut{}, fmt.Errorf("query is required")
	}
	ts, err := parseTime(in.Time, t.now())
	if err != nil {
		return nil, QueryOut{}, err
	}
	r, err := t.p.Query(ctx, in.Query, ts)
	if err != nil {
		return nil, QueryOut{}, err
	}
	out := QueryOut{ResultType: r.ResultType, TotalSeries: len(r.Series), Warnings: r.Warnings}
	if r.Scalar != nil {
		out.Scalar = r.Scalar.Value
		return nil, out, nil
	}
	limit := capOr(in.MaxSeries, t.limits.MaxSeries)
	for i, s := range r.Series {
		if i >= limit {
			out.Truncated = true
			break
		}
		sv := SeriesValue{Labels: s.Metric}
		if s.Value != nil {
			sv.Value, sv.Time = s.Value.Value, s.Value.Time
		} else if n := len(s.Values); n > 0 { // a range selector like up[5m]
			sv.Value, sv.Time = s.Values[n-1].Value, s.Values[n-1].Time
		}
		out.Series = append(out.Series, sv)
	}
	return nil, out, nil
}

// ---------- query_range ----------

type QueryRangeIn struct {
	Query     string `json:"query" jsonschema:"PromQL expression"`
	Start     string `json:"start,omitempty" jsonschema:"range start: RFC 3339, Unix seconds or relative like -6h. Default -1h"`
	End       string `json:"end,omitempty" jsonschema:"range end. Default now"`
	Step      string `json:"step,omitempty" jsonschema:"resolution like 30s, 1m, 5m. Default: range divided by 60"`
	MaxSeries int    `json:"max_series,omitempty" jsonschema:"cap on series returned (default 50)"`
}

type Point struct {
	Time  time.Time `json:"t"`
	Value string    `json:"v"`
}

type RangeSeries struct {
	Labels  map[string]string `json:"labels"`
	Min     *float64          `json:"min,omitempty"`
	Max     *float64          `json:"max,omitempty"`
	Avg     *float64          `json:"avg,omitempty"`
	Last    string            `json:"last"`
	Samples int               `json:"samples"`
	Points  []Point           `json:"points"`
}

type QueryRangeOut struct {
	Start       time.Time     `json:"start"`
	End         time.Time     `json:"end"`
	Step        string        `json:"step"`
	Series      []RangeSeries `json:"series"`
	TotalSeries int           `json:"total_series"`
	Truncated   bool          `json:"truncated"`
	Warnings    []string      `json:"warnings,omitempty"`
}

func (t *tools) queryRange(ctx context.Context, _ *mcp.CallToolRequest, in QueryRangeIn) (*mcp.CallToolResult, QueryRangeOut, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, QueryRangeOut{}, fmt.Errorf("query is required")
	}
	now := t.now()
	end, err := parseTime(in.End, now)
	if err != nil {
		return nil, QueryRangeOut{}, err
	}
	start := end.Add(-t.limits.DefaultRange)
	if in.Start != "" {
		if start, err = parseTime(in.Start, now); err != nil {
			return nil, QueryRangeOut{}, err
		}
	}
	if !start.Before(end) {
		return nil, QueryRangeOut{}, fmt.Errorf("start (%s) must be before end (%s)", start.Format(time.RFC3339), end.Format(time.RFC3339))
	}
	if end.Sub(start) > t.limits.MaxRange {
		return nil, QueryRangeOut{}, fmt.Errorf("range is longer than %s; pick a shorter range", t.limits.MaxRange)
	}
	step := end.Sub(start) / 60
	if in.Step != "" {
		if step, err = parseDuration(in.Step); err != nil {
			return nil, QueryRangeOut{}, err
		}
	}
	if step < time.Second {
		step = time.Second
	}
	// Prometheus refuses more than 11,000 points per series; stay well under.
	if end.Sub(start)/step > 10000 {
		return nil, QueryRangeOut{}, fmt.Errorf("step %s is too small for this range; use at least %s", step, (end.Sub(start) / 10000).Round(time.Second))
	}

	r, err := t.p.QueryRange(ctx, in.Query, start, end, step)
	if err != nil {
		return nil, QueryRangeOut{}, err
	}
	out := QueryRangeOut{Start: start.UTC(), End: end.UTC(), Step: step.String(), TotalSeries: len(r.Series), Warnings: r.Warnings}
	limit := capOr(in.MaxSeries, t.limits.MaxSeries)
	for i, s := range r.Series {
		if i >= limit {
			out.Truncated = true
			break
		}
		out.Series = append(out.Series, summarise(s, t.limits.MaxPoints))
	}
	return nil, out, nil
}

// summarise computes stats over every sample and keeps at most maxPoints
// evenly spaced points (always including the last one).
func summarise(s prom.Series, maxPoints int) RangeSeries {
	rs := RangeSeries{Labels: s.Metric, Samples: len(s.Values)}
	if len(s.Values) == 0 {
		return rs
	}
	rs.Last = s.Values[len(s.Values)-1].Value
	minV, maxV, sum, n := math.Inf(1), math.Inf(-1), 0.0, 0
	for _, v := range s.Values {
		f, err := v.Float()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		minV, maxV, sum, n = math.Min(minV, f), math.Max(maxV, f), sum+f, n+1
	}
	if n > 0 {
		avg := sum / float64(n)
		rs.Min, rs.Max, rs.Avg = &minV, &maxV, &avg
	}
	rs.Points = downsample(s.Values, maxPoints)
	return rs
}

func downsample(vals []prom.Sample, maxPoints int) []Point {
	if maxPoints <= 0 || len(vals) <= maxPoints {
		pts := make([]Point, len(vals))
		for i, v := range vals {
			pts[i] = Point{v.Time, v.Value}
		}
		return pts
	}
	pts := make([]Point, 0, maxPoints)
	stride := float64(len(vals)-1) / float64(maxPoints-1)
	for i := 0; i < maxPoints; i++ {
		v := vals[int(math.Round(float64(i)*stride))]
		pts = append(pts, Point{v.Time, v.Value})
	}
	return pts
}

// ---------- list_metrics ----------

type ListMetricsIn struct {
	Contains string `json:"contains,omitempty" jsonschema:"only names containing this text, case-insensitive"`
	Limit    int    `json:"limit,omitempty" jsonschema:"cap on names returned (default 200)"`
}

type ListMetricsOut struct {
	Names     []string `json:"names"`
	Total     int      `json:"total_matching"`
	Truncated bool     `json:"truncated"`
}

func (t *tools) listMetrics(ctx context.Context, _ *mcp.CallToolRequest, in ListMetricsIn) (*mcp.CallToolResult, ListMetricsOut, error) {
	names, err := t.p.MetricNames(ctx)
	if err != nil {
		return nil, ListMetricsOut{}, err
	}
	needle := strings.ToLower(strings.TrimSpace(in.Contains))
	var matched []string
	for _, n := range names {
		if needle == "" || strings.Contains(strings.ToLower(n), needle) {
			matched = append(matched, n)
		}
	}
	sort.Strings(matched)
	out := ListMetricsOut{Total: len(matched), Names: matched}
	if limit := capOr(in.Limit, t.limits.MaxListItems); len(matched) > limit {
		out.Names, out.Truncated = matched[:limit], true
	}
	if out.Names == nil {
		out.Names = []string{}
	}
	return nil, out, nil
}

// ---------- metric_metadata ----------

type MetadataIn struct {
	Metric string `json:"metric" jsonschema:"exact metric name, for example http_requests_total"`
}

type MetadataOut struct {
	Metric  string            `json:"metric"`
	Found   bool              `json:"found"`
	Entries []prom.MetricMeta `json:"entries,omitempty"`
	Hint    string            `json:"hint,omitempty"`
}

func (t *tools) metricMetadata(ctx context.Context, _ *mcp.CallToolRequest, in MetadataIn) (*mcp.CallToolResult, MetadataOut, error) {
	name := strings.TrimSpace(in.Metric)
	if name == "" {
		return nil, MetadataOut{}, fmt.Errorf("metric is required")
	}
	md, err := t.p.Metadata(ctx, name, 0)
	if err != nil {
		return nil, MetadataOut{}, err
	}
	out := MetadataOut{Metric: name, Entries: md[name], Found: len(md[name]) > 0}
	if !out.Found {
		out.Hint = "no metadata: check the name with list_metrics (histograms are listed as <name>_bucket, _sum and _count)"
	} else if out.Entries[0].Type == "counter" {
		out.Hint = "counter: only goes up, so query it with rate() or increase(), e.g. rate(" + name + "[5m])"
	} else if out.Entries[0].Type == "histogram" {
		out.Hint = "histogram: use histogram_quantile(0.95, sum by (le) (rate(" + name + "_bucket[5m])))"
	}
	return nil, out, nil
}

// ---------- list_alerts ----------

type ListAlertsIn struct {
	State string `json:"state,omitempty" jsonschema:"firing or pending; empty for both"`
}

type AlertOut struct {
	Name        string            `json:"name"`
	State       string            `json:"state"`
	Since       time.Time         `json:"since"`
	Value       string            `json:"value"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type ListAlertsOut struct {
	Alerts    []AlertOut `json:"alerts"`
	Firing    int        `json:"firing"`
	Pending   int        `json:"pending"`
	Truncated bool       `json:"truncated"`
}

func (t *tools) listAlerts(ctx context.Context, _ *mcp.CallToolRequest, in ListAlertsIn) (*mcp.CallToolResult, ListAlertsOut, error) {
	state := strings.ToLower(strings.TrimSpace(in.State))
	if state != "" && state != "firing" && state != "pending" {
		return nil, ListAlertsOut{}, fmt.Errorf("state must be firing, pending or empty, got %q", in.State)
	}
	alerts, err := t.p.Alerts(ctx)
	if err != nil {
		return nil, ListAlertsOut{}, err
	}
	out := ListAlertsOut{Alerts: []AlertOut{}}
	for _, a := range alerts {
		switch a.State {
		case "firing":
			out.Firing++
		case "pending":
			out.Pending++
		}
		if state != "" && a.State != state {
			continue
		}
		if len(out.Alerts) >= t.limits.MaxListItems {
			out.Truncated = true
			continue
		}
		out.Alerts = append(out.Alerts, AlertOut{
			Name: a.Labels["alertname"], State: a.State, Since: a.ActiveAt, Value: a.Value,
			Labels: a.Labels, Annotations: a.Annotations,
		})
	}
	// Firing first, then oldest first: the order an on-call engineer reads them.
	sort.SliceStable(out.Alerts, func(i, j int) bool {
		if out.Alerts[i].State != out.Alerts[j].State {
			return out.Alerts[i].State == "firing"
		}
		return out.Alerts[i].Since.Before(out.Alerts[j].Since)
	})
	return nil, out, nil
}

// ---------- list_targets ----------

type ListTargetsIn struct {
	Health string `json:"health,omitempty" jsonschema:"up, down or unknown; empty for all"`
}

type TargetOut struct {
	Job        string    `json:"job"`
	Instance   string    `json:"instance"`
	Health     string    `json:"health"`
	LastError  string    `json:"last_error,omitempty"`
	LastScrape time.Time `json:"last_scrape"`
	ScrapeURL  string    `json:"scrape_url"`
}

type ListTargetsOut struct {
	Targets   []TargetOut `json:"targets"`
	Up        int         `json:"up"`
	Down      int         `json:"down"`
	Unknown   int         `json:"unknown"`
	Truncated bool        `json:"truncated"`
}

func (t *tools) listTargets(ctx context.Context, _ *mcp.CallToolRequest, in ListTargetsIn) (*mcp.CallToolResult, ListTargetsOut, error) {
	health := strings.ToLower(strings.TrimSpace(in.Health))
	if health != "" && health != "up" && health != "down" && health != "unknown" {
		return nil, ListTargetsOut{}, fmt.Errorf("health must be up, down, unknown or empty, got %q", in.Health)
	}
	targets, err := t.p.Targets(ctx)
	if err != nil {
		return nil, ListTargetsOut{}, err
	}
	out := ListTargetsOut{Targets: []TargetOut{}}
	for _, tg := range targets {
		switch tg.Health {
		case "up":
			out.Up++
		case "down":
			out.Down++
		default:
			out.Unknown++
		}
		if health != "" && tg.Health != health {
			continue
		}
		if len(out.Targets) >= t.limits.MaxListItems {
			out.Truncated = true
			continue
		}
		out.Targets = append(out.Targets, TargetOut{
			Job: tg.Labels["job"], Instance: tg.Labels["instance"], Health: tg.Health,
			LastError: tg.LastError, LastScrape: tg.LastScrape, ScrapeURL: tg.ScrapeURL,
		})
	}
	// Down targets first: that is what the user asked about nine times out of ten.
	rank := map[string]int{"down": 0, "unknown": 1, "up": 2}
	sort.SliceStable(out.Targets, func(i, j int) bool {
		return rank[out.Targets[i].Health] < rank[out.Targets[j].Health]
	})
	return nil, out, nil
}

func capOr(asked, max int) int {
	if asked <= 0 || asked > max {
		return max
	}
	return asked
}
