.PHONY: all build test test-integration test-cover test-short lint fmt vet sec clean install run tui help

# Build variables
BINARY_NAME := cortex
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
DATE ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

# Go variables
GOBIN ?= $(shell go env GOPATH)/bin
GO_TAGS := sqlite_fts5

all: lint test build

## Build

build: ## Build the binary
	CGO_ENABLED=1 go build -tags $(GO_TAGS) -ldflags "$(LDFLAGS)" -o $(BINARY_NAME) ./cmd/cortex

install: ## Install the binary to GOBIN
	CGO_ENABLED=1 go install -tags $(GO_TAGS) -ldflags "$(LDFLAGS)" ./cmd/cortex

## Run

run: ## Run the MCP server (stdio)
	go run -tags $(GO_TAGS) ./cmd/cortex serve

run-http: ## Run the MCP server (Streamable HTTP transport)
	go run -tags $(GO_TAGS) ./cmd/cortex serve --transport http --port 9810

run-sse: ## Run the MCP server (SSE transport)
	go run -tags $(GO_TAGS) ./cmd/cortex serve --transport sse --port 9810

tui: ## Run the terminal UI
	go run -tags $(GO_TAGS) ./cmd/cortex tui

## Test

test: ## Run tests
	go test -tags $(GO_TAGS) -v -race ./...

test-cover: ## Run tests with coverage
	go test -tags $(GO_TAGS) -v -race -coverprofile=coverage.out -covermode=atomic ./...
	go tool cover -html=coverage.out -o coverage.html

test-short: ## Run tests (short mode)
	go test -tags $(GO_TAGS) -v -short ./...

test-integration: ## Run integration tests (requires Docker for pgvector conformance)
	go test -tags $(GO_TAGS) -v -race -run Conformance ./internal/storage/...

## Lint & Format

lint: ## Run golangci-lint
	golangci-lint run --build-tags=$(GO_TAGS) --timeout=5m

fmt: ## Format code
	gofmt -s -w .
	goimports -w -local github.com/petal-labs/cortex/v2 .

vet: ## Run go vet
	go vet -tags $(GO_TAGS) ./...

sec: ## Run gosec security scanner
	gosec -exclude-dir=.git -exclude-dir=vendor ./...

check: fmt vet lint sec ## Run all checks (fmt, vet, lint, sec)

## Dependencies

deps: ## Download dependencies
	go mod download

deps-update: ## Update dependencies
	go get -u ./...
	go mod tidy

deps-verify: ## Verify dependencies
	go mod verify

## Clean

clean: ## Remove build artifacts
	rm -f $(BINARY_NAME)
	rm -f coverage.out coverage.html
	go clean -cache

## Tools

tools: ## Install development tools
	go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
	go install golang.org/x/tools/cmd/goimports@latest
	go install github.com/securego/gosec/v2/cmd/gosec@latest

## Release
#
# Releases are cut entirely by CI: pushing a v* tag triggers
# .github/workflows/release.yml, which cross-compiles every platform with
# CGO, assembles the archives as cortex_<version>_<os>_<arch>, and publishes
# the GitHub release. A tag containing a hyphen (v1.0.0-rc1) is marked as a
# prerelease.
#
#   git tag -a v1.2.3 -m "Cortex 1.2.3" && git push origin v1.2.3
#
# There is no local release target: building the release artifacts requires
# the cross-compilation toolchains installed on the CI runners.

## Help

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-15s\033[0m %s\n", $$1, $$2}'
