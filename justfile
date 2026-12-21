[private]
_default:
    @just --list

# Run pre-commit on all files
lint:
    pre-commit run --all --show-diff-on-failure --color always

# Build the static binary
build:
    CGO_ENABLED=0 go build -o script-mcp .

# Run the Go test suite with the race detector
test:
    go test -race ./...

# gofmt check + vet + staticcheck + tests
check:
    #!/usr/bin/env bash
    set -euo pipefail
    unformatted="$(gofmt -l .)"
    if [ -n "${unformatted}" ]; then
        echo "gofmt: run 'gofmt -w' on:" >&2
        echo "${unformatted}" >&2
        exit 1
    fi
    go vet ./...
    staticcheck ./...
    go test ./...
