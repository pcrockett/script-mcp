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

# Tag the version on remote main and push it, triggering the release workflow
release:
    #!/usr/bin/env bash
    set -euo pipefail
    git fetch origin
    version="$(git show origin/main:main.go | sed -n 's/^const version = "\([^"]*\)"$/\1/p')"
    if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        echo "error: could not extract a valid semver from origin/main:main.go (got: '$version')" >&2
        exit 1
    fi
    # GitHub runs the workflow from the tagged commit's tree, so the tag must
    # point at a commit that actually contains release.yml.
    if ! git cat-file -e "origin/main:.github/workflows/release.yml" 2>/dev/null; then
        echo "error: origin/main has no .github/workflows/release.yml; push main first" >&2
        exit 1
    fi
    if git rev-parse -q --verify "refs/tags/v$version" >/dev/null; then
        echo "error: tag v$version already exists locally" >&2
        exit 1
    fi
    if git ls-remote --exit-code --tags origin "refs/tags/v$version" >/dev/null; then
        echo "error: tag v$version already exists on origin" >&2
        exit 1
    fi
    git tag -a "v$version" -m "v$version" origin/main
    git push origin "refs/tags/v$version"
    echo "tag v$version pushed; watch with: gh run list --workflow=release.yml --limit 1"
