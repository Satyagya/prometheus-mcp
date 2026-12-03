//go:build integration

// Integration test against a real Prometheus (the demo one):
//
//	make demo-up && sleep 90
//	go test -tags integration -v ./cmd/prometheus-mcp/
package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgainstRealPrometheus(t *testing.T) {
	url := os.Getenv("PROMETHEUS_URL")
	if url == "" {
		url = "http://localhost:9090"
	}
	bin := filepath.Join(t.TempDir(), "prometheus-mcp")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "PROMETHEUS_URL="+url)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "integration", Version: "0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	call := func(name string, args map[string]any) (map[string]any, string) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var text string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		if res.IsError {
			return nil, text
		}
		b, _ := json.Marshal(res.StructuredContent)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		t.Logf("%s %v -> %.300s", name, args, b)
		return m, text
	}

	tg, _ := call("list_targets", nil)
	if tg["up"].(float64) < 1 || tg["down"].(float64) < 1 {
		t.Errorf("want 1+ up and 1+ down target, got up=%v down=%v", tg["up"], tg["down"])
	}

	al, _ := call("list_alerts", nil)
	if al["firing"].(float64)+al["pending"].(float64) < 1 {
		t.Errorf("want the TargetDown alert pending or firing, got %v", al)
	}

	lm, _ := call("list_metrics", map[string]any{"contains": "prometheus_http_requests"})
	if lm["total_matching"].(float64) < 1 {
		t.Errorf("list_metrics found nothing: %v", lm)
	}

	md, _ := call("metric_metadata", map[string]any{"metric": "prometheus_http_requests_total"})
	if md["found"] != true || !strings.Contains(md["hint"].(string), "rate(") {
		t.Errorf("metadata = %v", md)
	}

	q, _ := call("query", map[string]any{"query": "up"})
	if q["result_type"] != "vector" || q["total_series"].(float64) < 2 {
		t.Errorf("query up = %v", q)
	}

	qr, _ := call("query_range", map[string]any{"query": "sum(rate(prometheus_http_requests_total[1m]))", "start": "-5m", "step": "15s"})
	if qr["total_series"].(float64) != 1 {
		t.Errorf("query_range = %v", qr)
	}

	if _, errText := call("query", map[string]any{"query": "up{"}); !strings.Contains(errText, "bad_data") {
		t.Errorf("bad PromQL should give a bad_data tool error, got %q", errText)
	}
}
