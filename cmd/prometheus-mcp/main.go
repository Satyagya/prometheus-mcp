// Command prometheus-mcp is a read-only Model Context Protocol server for
// Prometheus. It lets an AI assistant (Claude Desktop, Claude Code, Cursor,
// any MCP client) run PromQL, browse metrics and check alerts and targets,
// without any way to change or delete data.
//
// Usage:
//
//	PROMETHEUS_URL=http://localhost:9090 prometheus-mcp            # stdio
//	PROMETHEUS_URL=http://localhost:9090 prometheus-mcp -http :8080 # streamable HTTP
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/satyagya/prometheus-mcp/internal/prom"
	"github.com/satyagya/prometheus-mcp/internal/server"
)

func main() {
	// Logs go to stderr: on stdio, stdout belongs to the MCP protocol.
	log.SetOutput(os.Stderr)
	log.SetFlags(0)
	log.SetPrefix("prometheus-mcp: ")

	var (
		promURL   = flag.String("prometheus-url", envOr("PROMETHEUS_URL", "http://localhost:9090"), "Prometheus base URL (env PROMETHEUS_URL)")
		httpAddr  = flag.String("http", "", "serve MCP over streamable HTTP on this address (e.g. :8080) instead of stdio")
		timeout   = flag.Duration("timeout", 15*time.Second, "timeout per Prometheus request")
		maxSeries = flag.Int("max-series", server.DefaultLimits.MaxSeries, "most series a query returns")
		version   = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *version {
		fmt.Println(server.Version)
		return
	}

	client, err := prom.New(*promURL, prom.Options{
		BearerToken: os.Getenv("PROMETHEUS_TOKEN"), // never a flag: flags show up in `ps`
		Timeout:     *timeout,
	})
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Warn early if Prometheus is unreachable, but still start: it may come up later.
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if v, err := client.BuildInfo(pingCtx); err != nil {
		log.Printf("warning: cannot reach Prometheus at %s yet: %v", *promURL, err)
	} else {
		log.Printf("connected to Prometheus %s at %s", v, *promURL)
	}
	cancel()

	limits := server.DefaultLimits
	limits.MaxSeries = *maxSeries
	srv := server.New(client, limits)

	if *httpAddr == "" {
		if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatal(err)
		}
		return
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	hs := &http.Server{Addr: *httpAddr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = hs.Shutdown(shutdownCtx)
	}()
	log.Printf("serving MCP over HTTP on %s", *httpAddr)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
