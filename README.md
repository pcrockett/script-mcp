# script-mcp

An MCP (Model Context Protocol) server that exposes executable scripts as MCP tools over
Streamable HTTP.

Each executable file in the tools directory becomes one MCP tool, named after the file's
basename. Tool behavior lives entirely in the script; the server just launches it, wires
stdin/stdout, and enforces timeouts.

## Tool contract

A tool is any regular, executable, non-dotfile file whose name matches
`^[a-zA-Z0-9_-]{1,128}$`. Symlinks are followed, so tools can be symlinked into the
directory.

When the tool is called over MCP, the server runs the script and:

- pipes the call's `arguments` JSON to the script's **stdin** (`{}` if the call had no
  arguments or `null`),
- reads the script's **stdout** and returns it as the tool result. stdout must be a
  single JSON value; it is returned both as text content and as the result's
  `structuredContent`, unchanged except for trimming surrounding whitespace,
- if the script declared an `outputSchema` (see below), stdout is validated against it
  and a mismatch is reported as an error result,
- a non-zero **exit code** turns the call into an error result carrying stderr and the
  exit code,
- if the script runs longer than `--timeout`, it is killed and the call returns an error
  result.

To advertise itself, every script must support being invoked as `<script> discover`. It
must exit 0 within 10 seconds and print JSON to stdout:

```json
{
  "description": "What this tool does",
  "inputSchema": {"type": "object", "properties": {"message": {"type": "string"}}},
  "outputSchema": {"type": "object", "properties": {"message": {"type": "string"}}}
}
```

All keys are optional; `inputSchema` defaults to `{"type":"object"}`. When present,
`inputSchema` must be a JSON Schema with `"type":"object"` (an MCP requirement), and
both schemas must be self-contained (no remote `$ref`s); tools whose `discover` output
violates this, fails, times out, or is not valid JSON are skipped with a warning on
stderr.

### Example tool

```sh
#!/bin/sh
# Save as ~/.local/share/script-mcp/tools/upper and chmod +x.
# Requires jq for JSON parsing/encoding.
if [ "$1" = "discover" ]; then
  echo '{"description":"Uppercases the given text","inputSchema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]},"outputSchema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}}'
  exit 0
fi
# stdin holds the arguments JSON; extract .text, uppercase only that, and
# re-encode as JSON (jq handles escaping).
text=$(jq -r '.text')
upper=$(printf '%s' "$text" | tr '[:lower:]' '[:upper:]')
jq -cn --arg text "$upper" '{text: $text}'
```

### Same tool in nushell

Tools can be written in any language. Here is the same `upper` tool in nushell — the
`discover` subcommand prints the metadata, and stdin carries the arguments JSON:

```nushell
#!/usr/bin/env -S nu --stdin
# Save as ~/.local/share/script-mcp/tools/upper-nu and chmod +x.
# Requires nushell.

def main [] {
  let payload = $in | from json
  { text: ($payload.text | str uppercase) } | to json --raw | print
}

def "main discover" [] {
  {
    description: "Uppercases the given text"
    inputSchema: {
      type: "object"
      properties: { text: { type: "string" } }
      required: [text]
    }
    outputSchema: {
      type: "object"
      properties: { text: { type: "string" } }
      required: [text]
    }
  } | to json --raw | print
}
```

## Tools directory resolution

The directory is resolved in this order (first match wins):

1. `--tools-dir` flag
2. `SCRIPT_MCP_TOOLS_DIR` env var
3. `$XDG_DATA_HOME/script-mcp/tools`
4. `~/.local/share/script-mcp/tools`

The directory is scanned at startup and again on every incoming `tools/list` request, so
scripts can be added, removed, or edited while the server runs.

## Flags and environment

| Flag          | Env                    | Default                | Meaning                       |
| ------------- | ---------------------- | ---------------------- | ----------------------------- |
| `--addr`      | `SCRIPT_MCP_ADDR`      | `127.0.0.1:8734`       | HTTP listen address           |
| `--tools-dir` | `SCRIPT_MCP_TOOLS_DIR` | XDG resolution (above) | Directory of tool scripts     |
| `--timeout`   | `SCRIPT_MCP_TIMEOUT`   | `120s`                 | Per tool call execution limit |
| `--debug`     | `SCRIPT_MCP_DEBUG`     | `false`                | Debug logging to stderr       |
| `--version`   | —                      | —                      | Print version and exit        |

Flags override env vars, which override the defaults. An env var with an invalid value
(e.g. `SCRIPT_MCP_TIMEOUT=bogus`) prints a warning and falls back to the default.

`--version` output includes the VCS revision (short git sha, `dirty` if the build tree
was modified) when the binary was built from a git checkout.

The MCP endpoint is served at `/mcp` (Streamable HTTP only, JSON responses; no stdio
transport). POST request bodies are capped at 16 MiB (larger bodies get `413`);
GET/DELETE get `405`.

## Deployment: expose a laptop's tools to a remote sandbox

script-mcp binds to loopback by default and has no authentication, so it is meant to be
reached through an SSH tunnel rather than exposed directly. To make the laptop's local
tools available to an opencode instance running on a remote sandbox host, dial out from
the laptop with a reverse forward:

```sh
ssh -R 8734:127.0.0.1:8734 <sandbox-host>
```

This binds `127.0.0.1:8734` on the sandbox side (loopback only, by default) and forwards
it to the laptop's server. Then point opencode at it in the sandbox's config:

```json
{
  "mcp": {
    "servers": {
      "script-mcp": {
        "type": "remote",
        "url": "http://127.0.0.1:8734/mcp",
        "oauth": false
      }
    }
  }
}
```

Security notes:

- The server binds loopback only (`127.0.0.1:8734`) unless told otherwise.
- The SDK's DNS-rebinding protection is left enabled: requests arriving via a loopback
  address with a non-loopback `Host` header are rejected.
- There is no authentication. Whoever can reach `/mcp` can execute your scripts. The SSH
  tunnel is the trust boundary — keep the remote bind on loopback and do not add
  `GatewayPorts yes` unless you understand the consequences.

## Build

```sh
CGO_ENABLED=0 go build -o script-mcp .
```

## Releasing

To cut a release: bump `const version` in `main.go`, push to `main`, then run `just
release`. The recipe tags the commit on remote `main` as `v<version>` (refusing if the
tag already exists) and pushes the tag, which triggers the Release workflow. That
workflow runs `just check`, builds linux/darwin amd64/arm64 binaries, and creates a
GitHub release with the binaries and a `checksums.txt` attached.
