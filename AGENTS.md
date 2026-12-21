# script-mcp

An MCP (Model Context Protocol) server that exposes executable scripts as MCP tools over
Streamable HTTP. See [README.md](README.md) for the tool contract, flags, and
deployment.

## Git operations

Don't commit or push unless the user explicitly asks.

## Commands

Everything goes through `just`; tools are managed by mise (see `mise.toml`):

- `just lint` — pre-commit on all files; required before pushing
- `just check` — gofmt check + `go vet` + `staticcheck` + `go test`
- `just test` — `go test -race ./...`
- `just build` — static binary (`CGO_ENABLED=0 go build -o script-mcp .`)

## Conventions

- Go: gofmt-clean (tabs), `go vet` and `staticcheck` must pass.
- Commit messages: lowercase imperative subject (e.g. `add nushell example`).
- Shell: shfmt + shellcheck clean (see `.shellcheckrc`). Multi-line justfile recipes use
  `#!/usr/bin/env bash` with `set -euo pipefail`.
- GitHub Actions (`.github/workflows/`): pin every action by commit SHA with a `#
  vX.Y.Z` comment; keep top-level `permissions: {}` and grant only what a job needs at
  the job level; never interpolate `${{ }}` inside `run:` — pass values through `env`.
  Workflows are audited by zizmor/arbitre/ryl/yamlfmt via `just lint`.
- Go caching exists only in the CI `test` job (actions/cache for `~/go/pkg/mod` and
  `~/.cache/go-build`, keyed on `go.sum`). The Release workflow intentionally uses no
  caching (mise runs with `cache: false`, no Go cache steps) to protect release
  artifacts from cache poisoning, since that job publishes binaries with `contents:
  write`.
- Formatting is enforced by pre-commit: dprint for Markdown (wrap 88), yamlfmt for YAML,
  gofmt for Go, shfmt for shell. Run `just lint` and keep its auto-fixes.

## Releasing

1. Bump `const version` in `main.go` and push `main`.
2. Run `just release`.

`just release` tags the `origin/main` commit as `v<version>` and pushes only the tag.
The Release workflow (`.github/workflows/release.yml`) then runs `just check`, builds
`script-mcp-{linux,darwin}-{amd64,arm64}` plus `checksums.txt`, creates the GitHub
release, and uploads the artifacts to it.
