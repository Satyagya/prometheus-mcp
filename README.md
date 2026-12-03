# prometheus-mcp

A read-only [Model Context Protocol](https://modelcontextprotocol.io) server for Prometheus, written in Go.

It lets an AI assistant (Claude Desktop, Claude Code, Cursor or any MCP client) look at your monitoring the way an on-call engineer does: which targets are down, which alerts are firing, what a metric means, and what it did over the last few hours. It cannot change or delete anything.

```
You:    Why is the TargetDown alert firing?
Claude: (list_alerts, list_targets) checkout-api:8080 has been down since 09:12.
        The last scrape failed with "no such host", so the service is not
        running or its DNS name is wrong, rather than slow.
```

## Tools

| Tool | What it does |
|---|---|
| `query` | Instant PromQL query: the current value of each matching series. |
| `query_range` | PromQL over a time range. Returns min, max, average and last per series, plus up to 120 evenly spaced points, so a 24-hour graph fits in a model's context. |
| `list_metrics` | Metric names, filtered by a substring. Finds the right metric before querying. |
| `metric_metadata` | Type, help text and unit, with a hint (counters need `rate()`, histograms need `histogram_quantile()`). |
| `list_alerts` | Pending and firing alerts, firing and oldest first. |
| `list_targets` | Scrape targets and their health, down first, with the last scrape error. |

Times accept RFC 3339, Unix seconds, `now`, or relative forms like `-6h`, `30m ago`, `-2d`.

## Safe by design

- **Read-only.** The HTTP client can only send `GET` requests, and only to a fixed list of query endpoints. Admin endpoints (delete series, snapshot, shutdown) cannot be reached, whatever the model asks. A test checks this.
- **Small answers.** Series, points and list items are capped, and responses over 4 MiB are refused with a hint to narrow the query. Range queries are capped at 31 days and 10,000 steps.
- **Clear errors.** Bad PromQL comes back as a tool error with Prometheus' own message, so the model can fix its query and retry.
- **Every tool is marked `readOnlyHint`**, so clients can run it without asking each time.
- **The token stays out of `ps`.** A bearer token is read from `PROMETHEUS_TOKEN`, never from a flag.

## Install

```bash
go install github.com/satyagya/prometheus-mcp/cmd/prometheus-mcp@latest
```

Needs Go 1.25 or newer. Or clone and run `make build` (binary in `bin/`).

## Use it

**Claude Code**

```bash
claude mcp add prometheus -e PROMETHEUS_URL=http://localhost:9090 -- prometheus-mcp
```

**Claude Desktop** (`claude_desktop_config.json`)

```json
{
  "mcpServers": {
    "prometheus": {
      "command": "prometheus-mcp",
      "env": { "PROMETHEUS_URL": "http://localhost:9090" }
    }
  }
}
```

**Over HTTP** (streamable HTTP transport, for remote clients):

```bash
PROMETHEUS_URL=http://localhost:9090 prometheus-mcp -http :8080
```

| Setting | Default | Notes |
|---|---|---|
| `PROMETHEUS_URL` or `-prometheus-url` | `http://localhost:9090` | A path prefix works too, e.g. `https://example.com/prometheus` |
| `PROMETHEUS_TOKEN` | none | Sent as `Authorization: Bearer ...` |
| `-timeout` | `15s` | Per Prometheus request |
| `-max-series` | `50` | Most series a query returns |
| `-http` | off (stdio) | Address for the HTTP transport |

Any Prometheus-compatible API works: Prometheus, Thanos Query, VictoriaMetrics, Mimir (with its `/prometheus` prefix).

## Try it in two minutes

```bash
make demo-up        # Prometheus with one healthy and one broken target
make build
claude mcp add prometheus -e PROMETHEUS_URL=http://localhost:9090 -- "$PWD/bin/prometheus-mcp"
```

Wait about a minute for the `TargetDown` alert to fire, then ask: "Is anything broken in Prometheus right now, and why?" `make demo-down` cleans up.

## Develop

```bash
make test         # unit tests, MCP protocol tests and a stdio test of the real binary
make integration  # every tool against the real demo Prometheus (run make demo-up first)
make lint
```

Layout:

```
cmd/prometheus-mcp/   main: flags, stdio or HTTP transport
internal/prom/        read-only Prometheus HTTP client (GET only, path allow-list, size cap)
internal/server/      MCP tools, input validation, result shaping
demo/                 docker compose setup for the demo
```

Tests run the tools through a real MCP client over in-memory transports against a fake Prometheus, so they cover the same JSON-RPC path a real client uses. Built on the official [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk).

## Why I built it

I spent a year and a half on a large metrics platform: I moved about 30,000 Grafana dashboards from OpenTSDB to Prometheus with a Go tool I wrote. Most incident time goes on the same first five minutes: what is down, what is firing, which metric shows it. This server gives an assistant exactly those questions, and nothing that could make an incident worse.

## License

MIT
