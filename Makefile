VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/satyagya/prometheus-mcp/internal/server.Version=$(VERSION)

.PHONY: build test integration lint demo-up demo-down

build:
	go build -ldflags "$(LDFLAGS)" -o bin/prometheus-mcp ./cmd/prometheus-mcp

test:
	go test -race -count=1 ./...

integration: ## needs `make demo-up` and about a minute for the alert
	go test -tags integration -count=1 -v ./cmd/prometheus-mcp/

lint:
	gofmt -l . | (! grep .) && go vet ./...

demo-up:
	docker compose -f demo/docker-compose.yml up -d
	@echo "Prometheus on http://localhost:9090 . The TargetDown alert fires after about a minute."

demo-down:
	docker compose -f demo/docker-compose.yml down
