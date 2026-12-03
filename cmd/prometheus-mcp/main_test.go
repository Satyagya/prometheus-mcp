package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestBinaryOverStdio builds the real binary, starts it the way Claude
// Desktop does (a child process speaking MCP on stdin and stdout) and calls
// a tool end to end.
func TestBinaryOverStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	var gotAuth string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/v1/status/buildinfo":
			fmt.Fprint(w, `{"status":"success","data":{"version":"test"}}`)
		case "/api/v1/targets":
			fmt.Fprint(w, `{"status":"success","data":{"activeTargets":[
				{"labels":{"job":"api","instance":"api:8080"},"health":"down","lastError":"connection refused"}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	bin := filepath.Join(t.TempDir(), "prometheus-mcp")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "PROMETHEUS_URL="+fake.URL, "PROMETHEUS_TOKEN=t0ken")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "smoke", Version: "0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_targets", Arguments: map[string]any{"health": "down"}})
	if err != nil || res.IsError {
		t.Fatalf("call: err=%v res=%+v", err, res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var out struct {
		Down    int `json:"down"`
		Targets []struct {
			Job       string `json:"job"`
			LastError string `json:"last_error"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Down != 1 || out.Targets[0].Job != "api" || out.Targets[0].LastError != "connection refused" {
		t.Errorf("out = %s", b)
	}
	if gotAuth != "Bearer t0ken" {
		t.Errorf("auth header = %q, want token from PROMETHEUS_TOKEN", gotAuth)
	}
}
