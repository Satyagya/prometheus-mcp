package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/satyagya/prometheus-mcp/internal/prom"
)

var fixedNow = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// fakePrometheus answers the endpoints the tools use with canned data.
func fakePrometheus(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/query", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		switch {
		case q == "bad{":
			w.WriteHeader(400)
			fmt.Fprint(w, `{"status":"error","errorType":"bad_data","error":"unexpected end of input"}`)
		case q == "many":
			var parts []string
			for i := 0; i < 80; i++ {
				parts = append(parts, fmt.Sprintf(`{"metric":{"i":"%d"},"value":[1764756000,"%d"]}`, i, i))
			}
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[%s]}}`, strings.Join(parts, ","))
		default:
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"__name__":"up","job":"prometheus"},"value":[1764756000,"1"]},
				{"metric":{"__name__":"up","job":"broken-app"},"value":[1764756000,"0"]}]}}`)
		}
	})
	mux.HandleFunc("/api/v1/query_range", func(w http.ResponseWriter, r *http.Request) {
		var vals []string
		for i := 0; i < 300; i++ {
			vals = append(vals, fmt.Sprintf(`[%d,"%d"]`, 1764750000+i*15, i))
		}
		vals = append(vals, `[1764760000,"NaN"]`)
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"job":"api"},"values":[%s]}]}}`, strings.Join(vals, ","))
	})
	mux.HandleFunc("/api/v1/label/__name__/values", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":["up","http_requests_total","go_goroutines","prometheus_http_requests_total"]}`)
	})
	mux.HandleFunc("/api/v1/metadata", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("metric") == "http_requests_total" {
			fmt.Fprint(w, `{"status":"success","data":{"http_requests_total":[{"type":"counter","help":"Total HTTP requests.","unit":""}]}}`)
			return
		}
		fmt.Fprint(w, `{"status":"success","data":{}}`)
	})
	mux.HandleFunc("/api/v1/alerts", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":{"alerts":[
			{"labels":{"alertname":"HighLatency","severity":"warning"},"annotations":{},"state":"pending","activeAt":"2026-12-03T09:50:00Z","value":"0.7"},
			{"labels":{"alertname":"TargetDown","job":"broken-app"},"annotations":{"summary":"broken-app is down"},"state":"firing","activeAt":"2026-12-03T09:00:00Z","value":"0"}]}}`)
	})
	mux.HandleFunc("/api/v1/targets", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"success","data":{"activeTargets":[
			{"labels":{"job":"prometheus","instance":"localhost:9090"},"scrapeUrl":"http://localhost:9090/metrics","health":"up","lastError":"","lastScrape":"2026-12-03T09:59:50Z"},
			{"labels":{"job":"broken-app","instance":"broken-app:8080"},"scrapeUrl":"http://broken-app:8080/metrics","health":"down","lastError":"dial tcp: lookup broken-app: no such host","lastScrape":"2026-12-03T09:59:55Z"}]}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// session wires a real MCP client to the server over in-memory transports,
// so tests go through the same JSON-RPC path a real client uses.
func session(t *testing.T) *mcp.ClientSession {
	t.Helper()
	p, err := prom.New(fakePrometheus(t).URL, prom.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := newWithClock(p, DefaultLimits, func() time.Time { return fixedNow })
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call invokes a tool and decodes its structured output into out.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	if out != nil && !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("decode %s output: %v", name, err)
		}
	}
	return res
}

func errText(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

func TestAllToolsListedAndReadOnly(t *testing.T) {
	cs := session(t)
	want := map[string]bool{"query": true, "query_range": true, "list_metrics": true, "metric_metadata": true, "list_alerts": true, "list_targets": true}
	got := 0
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if !want[tool.Name] {
			t.Errorf("unexpected tool %q", tool.Name)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %q is not marked read-only", tool.Name)
		}
		got++
	}
	if got != len(want) {
		t.Errorf("got %d tools, want %d", got, len(want))
	}
}

func TestQueryTool(t *testing.T) {
	cs := session(t)
	var out QueryOut
	call(t, cs, "query", map[string]any{"query": "up"}, &out)
	if out.ResultType != "vector" || len(out.Series) != 2 || out.Truncated {
		t.Fatalf("out = %+v", out)
	}
	if out.Series[1].Labels["job"] != "broken-app" || out.Series[1].Value != "0" {
		t.Errorf("series[1] = %+v", out.Series[1])
	}
}

func TestQueryTruncates(t *testing.T) {
	cs := session(t)
	var out QueryOut
	call(t, cs, "query", map[string]any{"query": "many", "max_series": 10}, &out)
	if len(out.Series) != 10 || out.TotalSeries != 80 || !out.Truncated {
		t.Fatalf("len=%d total=%d truncated=%v", len(out.Series), out.TotalSeries, out.Truncated)
	}
}

func TestQueryErrorsAreToolErrors(t *testing.T) {
	cs := session(t)
	cases := map[string]map[string]any{
		"bad_data":          {"query": "bad{"},
		"query is required": {"query": "  "},
		"cannot read time":  {"query": "up", "time": "yesterday-ish"},
	}
	for want, args := range cases {
		res := call(t, cs, "query", args, nil)
		if !res.IsError || !strings.Contains(errText(res), want) {
			t.Errorf("args %v: IsError=%v text=%q, want error containing %q", args, res.IsError, errText(res), want)
		}
	}
}

func TestQueryRangeSummarisesAndDownsamples(t *testing.T) {
	cs := session(t)
	var out QueryRangeOut
	call(t, cs, "query_range", map[string]any{"query": "rate(x[5m])", "start": "-6h"}, &out)
	if len(out.Series) != 1 {
		t.Fatalf("series = %d", len(out.Series))
	}
	s := out.Series[0]
	if s.Samples != 301 || len(s.Points) != DefaultLimits.MaxPoints {
		t.Errorf("samples=%d points=%d", s.Samples, len(s.Points))
	}
	// NaN is skipped in stats but kept as the honest last value.
	if *s.Min != 0 || *s.Max != 299 || s.Last != "NaN" {
		t.Errorf("min=%v max=%v last=%q", *s.Min, *s.Max, s.Last)
	}
	if !out.Start.Equal(fixedNow.Add(-6*time.Hour)) || out.Step != "6m0s" {
		t.Errorf("start=%v step=%s", out.Start, out.Step)
	}
}

func TestQueryRangeValidation(t *testing.T) {
	cs := session(t)
	cases := map[string]map[string]any{
		"must be before":       {"query": "up", "start": "-1h", "end": "-2h"},
		"longer than":          {"query": "up", "start": "-60d"},
		"too small":            {"query": "up", "start": "-7d", "step": "1s"},
		"cannot read duration": {"query": "up", "step": "fast"},
	}
	for want, args := range cases {
		res := call(t, cs, "query_range", args, nil)
		if !res.IsError || !strings.Contains(errText(res), want) {
			t.Errorf("args %v: text=%q, want error containing %q", args, errText(res), want)
		}
	}
}

func TestListMetrics(t *testing.T) {
	cs := session(t)
	var out ListMetricsOut
	call(t, cs, "list_metrics", map[string]any{"contains": "HTTP"}, &out)
	if out.Total != 2 || out.Names[0] != "http_requests_total" {
		t.Fatalf("out = %+v", out)
	}
	call(t, cs, "list_metrics", map[string]any{"limit": 1}, &out)
	if len(out.Names) != 1 || !out.Truncated || out.Total != 4 {
		t.Fatalf("limit: out = %+v", out)
	}
	call(t, cs, "list_metrics", map[string]any{"contains": "nothing-matches"}, &out)
	if out.Names == nil || len(out.Names) != 0 {
		t.Fatalf("empty: out = %+v", out)
	}
}

func TestMetricMetadata(t *testing.T) {
	cs := session(t)
	var out MetadataOut
	call(t, cs, "metric_metadata", map[string]any{"metric": "http_requests_total"}, &out)
	if !out.Found || out.Entries[0].Type != "counter" || !strings.Contains(out.Hint, "rate(") {
		t.Fatalf("out = %+v", out)
	}
	call(t, cs, "metric_metadata", map[string]any{"metric": "nope"}, &out)
	if out.Found || !strings.Contains(out.Hint, "list_metrics") {
		t.Fatalf("missing: out = %+v", out)
	}
}

func TestListAlerts(t *testing.T) {
	cs := session(t)
	var out ListAlertsOut
	call(t, cs, "list_alerts", nil, &out)
	if out.Firing != 1 || out.Pending != 1 || len(out.Alerts) != 2 {
		t.Fatalf("out = %+v", out)
	}
	if out.Alerts[0].Name != "TargetDown" {
		t.Errorf("firing alert should come first, got %q", out.Alerts[0].Name)
	}
	call(t, cs, "list_alerts", map[string]any{"state": "pending"}, &out)
	if len(out.Alerts) != 1 || out.Alerts[0].Name != "HighLatency" {
		t.Fatalf("pending: out = %+v", out)
	}
	if res := call(t, cs, "list_alerts", map[string]any{"state": "resolved"}, nil); !res.IsError {
		t.Error("state=resolved should be an error")
	}
}

func TestListTargets(t *testing.T) {
	cs := session(t)
	var out ListTargetsOut
	call(t, cs, "list_targets", nil, &out)
	if out.Up != 1 || out.Down != 1 || out.Targets[0].Health != "down" {
		t.Fatalf("out = %+v", out)
	}
	if !strings.Contains(out.Targets[0].LastError, "no such host") {
		t.Errorf("last error = %q", out.Targets[0].LastError)
	}
	call(t, cs, "list_targets", map[string]any{"health": "up"}, &out)
	if len(out.Targets) != 1 || out.Targets[0].Job != "prometheus" {
		t.Fatalf("up: out = %+v", out)
	}
}

func TestUnknownArgumentRejected(t *testing.T) {
	cs := session(t)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "query", Arguments: map[string]any{"query": "up", "delete": true}})
	if err == nil && !res.IsError {
		t.Error("an unknown argument should be rejected by the input schema")
	}
}
