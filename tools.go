package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	defaultAddr        = "127.0.0.1:8734"
	defaultTimeout     = 120 * time.Second
	discoverTimeout    = 10 * time.Second
	defaultInputSchema = `{"type":"object"}`
	toolsDirPrefix     = "script-mcp/tools"
)

var toolNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// scriptTool is one executable file in the tools directory.
type scriptTool struct {
	Name         string
	Path         string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
}

type discoverInfo struct {
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
}

func envString(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback, fmt.Errorf("invalid %s=%q: %w", key, v, err)
	}
	return d, nil
}

func envBool(key string, fallback bool) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback, fmt.Errorf("invalid %s=%q: %w", key, v, err)
	}
	return b, nil
}

// resolveToolsDir returns the tools directory: SCRIPT_MCP_TOOLS_DIR, else
// $XDG_DATA_HOME/script-mcp/tools, else $HOME/.local/share/script-mcp/tools.
func resolveToolsDir() string {
	if dir := envString("SCRIPT_MCP_TOOLS_DIR", ""); dir != "" {
		return dir
	}
	if dataHome := envString("XDG_DATA_HOME", ""); dataHome != "" {
		return filepath.Join(dataHome, toolsDirPrefix)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".local/share", toolsDirPrefix)
	}
	return filepath.Join(home, ".local/share", toolsDirPrefix)
}

// scanToolsDir lists the runnable scripts in dir. Entries that are dotfiles,
// not regular files, or not executable are ignored; entries whose name does
// not match the tool name rules produce a warning. Each remaining entry is
// probed with `<script> discover`; failures are skipped with a warning.
// Symlinks are followed (os.Stat), so tools may be symlinked into the dir.
func scanToolsDir(ctx context.Context, dir string, logger *slog.Logger) ([]scriptTool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var tools []scriptTool
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := os.Stat(full)
		if err != nil {
			logger.Warn("cannot stat entry in tools dir", "path", full, "err", err)
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Mode().Perm()&0o111 == 0 {
			continue
		}
		if !toolNameRE.MatchString(name) {
			logger.Warn("ignoring script with invalid tool name", "path", full)
			continue
		}
		tool, ok := discoverScript(ctx, full, name, logger)
		if !ok {
			continue
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

// discoverScript runs `<script> discover` and parses its stdout as JSON. It
// reports ok=false if the script fails, times out, or emits unusable output.
func discoverScript(ctx context.Context, path, name string, logger *slog.Logger) (scriptTool, bool) {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()

	stdout, _, err := runCommand(ctx, path, []string{"discover"}, nil)
	if err != nil {
		if ctx.Err() != nil {
			logger.Warn("skipping tool: discover timed out", "tool", name, "path", path)
		} else {
			logger.Warn("skipping tool: discover failed", "tool", name, "path", path, "err", err)
		}
		return scriptTool{}, false
	}

	var info discoverInfo
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &info); err != nil {
		logger.Warn("skipping tool: discover stdout is not valid JSON", "tool", name, "path", path, "err", err)
		return scriptTool{}, false
	}

	tool := scriptTool{
		Name:        name,
		Path:        path,
		Description: info.Description,
	}
	if len(bytes.TrimSpace(info.InputSchema)) > 0 && !bytes.Equal(bytes.TrimSpace(info.InputSchema), []byte("null")) {
		// The SDK panics in AddTool unless the input schema is type "object",
		// so reject anything else here.
		if err := checkSchema(info.InputSchema, true); err != nil {
			logger.Warn("skipping tool: invalid inputSchema", "tool", name, "path", path, "err", err)
			return scriptTool{}, false
		}
		tool.InputSchema = info.InputSchema
	} else {
		tool.InputSchema = json.RawMessage(defaultInputSchema)
	}
	if len(bytes.TrimSpace(info.OutputSchema)) > 0 && !bytes.Equal(bytes.TrimSpace(info.OutputSchema), []byte("null")) {
		if err := checkSchema(info.OutputSchema, false); err != nil {
			logger.Warn("skipping tool: invalid outputSchema", "tool", name, "path", path, "err", err)
			return scriptTool{}, false
		}
		tool.OutputSchema = info.OutputSchema
	}
	return tool, true
}

// validSchemaTypes are the JSON Schema type keywords (draft 2020-12).
var validSchemaTypes = map[string]bool{
	"object": true, "array": true, "string": true, "number": true,
	"integer": true, "boolean": true, "null": true,
}

// checkSchema verifies that raw is a resolvable JSON Schema. requireObject
// additionally demands "type":"object", which MCP mandates for tool input
// schemas (the SDK panics in AddTool otherwise). Unknown type keywords are
// rejected because jsonschema-go accepts them at unmarshal time but fails on
// them at validation time.
func checkSchema(raw json.RawMessage, requireObject bool) error {
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return err
	}
	if requireObject && schema.Type != "object" {
		return fmt.Errorf(`schema must have "type":"object", got %q`, schema.Type)
	}
	if schema.Type != "" && !validSchemaTypes[schema.Type] {
		return fmt.Errorf("unknown schema type %q", schema.Type)
	}
	for _, t := range schema.Types {
		if !validSchemaTypes[t] {
			return fmt.Errorf("unknown schema type %q", t)
		}
	}
	if _, err := schema.Resolve(nil); err != nil {
		return err
	}
	return nil
}

// invokeResult describes the outcome of running a script.
type invokeResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Timeout  bool
}

// invokeScript runs the script with the arguments JSON piped to its stdin.
// The call is bounded by timeout and by ctx cancellation.
func invokeScript(ctx context.Context, path string, args json.RawMessage, timeout time.Duration) (*invokeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdout, stderr, err := runCommand(ctx, path, nil, args)
	res := &invokeResult{Stdout: stdout, Stderr: stderr}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.Timeout = true
			return res, nil
		}
		// Cancelled by the caller (e.g. client disconnect or server shutdown):
		// the output is partial, so report it as an error rather than success.
		return nil, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return nil, err
}

// runCommand executes path with the given arguments, piping stdin, and
// captures both output streams. The child runs in its own process group so a
// timeout kill takes down grandchildren holding the output pipes.
func runCommand(ctx context.Context, path string, args []string, stdin []byte) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return os.ErrProcessDone
	}
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = bytes.NewReader(stdin)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}
