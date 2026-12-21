# script-mcp

An MCP server that exposes scripts and executables as tools for AI agents to use.

Each executable file in the tools directory becomes one MCP tool, named after the file's
basename. Tool behavior lives entirely in the script; the server just launches it, wires
stdin/stdout, and enforces timeouts.

## How tools work

A tool is just an executable file. It could be written in a scripting language like
Bash, Python, Nushell... or compiled language like Rust and Go. Tools only have four
requirements:

1. Be an executable file
2. Accept JSON arguments via stdin
3. Write JSON output via stdout
4. Write metadata to stdout when invoked with a `discover` argument

If you like Bash scripting, here's an example `echo` tool:

```sh
#!/usr/bin/env bash
# Save as ~/.local/share/script-mcp/tools/upper and chmod +x.
# Requires jq for JSON parsing/encoding.

if [ "$1" = "discover" ]; then
  echo '
  {
    "description": "Uppercases the given text",
    "inputSchema": {
      "type": "object",
      "properties": {"text": {"type": "string"}},
      "required": ["text"]
    },
    "outputSchema": {
      "type": "object",
      "properties": {"text": {"type": "string"}},
      "required": ["text"]
    }
  }
'
  exit 0
fi

# stdin holds the arguments JSON; extract .text, uppercase only that, and
# re-encode as JSON (jq handles escaping).
text="$(jq -r '.text')"
upper="$(printf '%s' "$text" | tr '[:lower:]' '[:upper:]')"
jq -cn --arg text "$upper" '{text: $text}'
```

Here is the same `upper` tool in nushell, which is particularly well-suited for this:

```nushell
#!/usr/bin/env -S nu --stdin
# Save as ~/.local/share/script-mcp/tools/upper-nu and chmod +x.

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

## Tool discovery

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

Flags override env vars, which override the defaults. An env var with an invalid value
(e.g. `SCRIPT_MCP_TIMEOUT=bogus`) prints a warning and falls back to the default.

The MCP endpoint is served at `/mcp` (Streamable HTTP only, JSON responses; no stdio
transport). POST request bodies are capped at 16 MiB (larger bodies get `413`);
GET/DELETE get `405`.

## Use case: Allowing an AI sandbox to access tools on a local machine

script-mcp binds to loopback by default and has no authentication, so it is meant to be
reached through an SSH tunnel or local process rather than exposed directly. To make a
set of local tools available to an opencode instance running on a remote sandbox host,
first launch script-mcp, then dial out from the laptop with a reverse forward:

```sh
ssh -R 8734:127.0.0.1:8734 <sandbox-host>
```

This binds `127.0.0.1:8734` on the sandbox side and forwards it to the local script-mcp
server. Then point opencode inside the sandbox at it via config:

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

Dev-time and CI tools are managed with [mise](https://mise.jdx.dev/).

```sh
mise install
just build
```

## Releasing

To cut a release: bump `const version` in `main.go`, push to `main`, then run `just
release`. The recipe tags the commit on remote `main` as `v<version>` (refusing if the
tag already exists) and pushes the tag, which triggers the Release workflow. That
workflow runs `just check`, builds linux/darwin amd64/arm64 binaries, and creates a
GitHub release with the binaries and a `checksums.txt` attached.
