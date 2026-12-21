package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, content string, executable bool) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if executable {
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError + 1}))
}

func TestResolveToolsDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	t.Run("xdg set", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "/xdg/data")
		t.Setenv("SCRIPT_MCP_TOOLS_DIR", "")
		if got, want := resolveToolsDir(), "/xdg/data/script-mcp/tools"; got != want {
			t.Fatalf("resolveToolsDir() = %q, want %q", got, want)
		}
	})

	t.Run("xdg unset", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("SCRIPT_MCP_TOOLS_DIR", "")
		want := filepath.Join(home, ".local/share/script-mcp/tools")
		if got := resolveToolsDir(); got != want {
			t.Fatalf("resolveToolsDir() = %q, want %q", got, want)
		}
	})

	t.Run("env overrides xdg", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "/xdg/data")
		t.Setenv("SCRIPT_MCP_TOOLS_DIR", "/elsewhere")
		if got, want := resolveToolsDir(), "/elsewhere"; got != want {
			t.Fatalf("resolveToolsDir() = %q, want %q", got, want)
		}
	})
}

func TestEnvHelpers(t *testing.T) {
	t.Run("envString", func(t *testing.T) {
		t.Setenv("SCRIPT_MCP_TEST_STR", "value")
		if got, want := envString("SCRIPT_MCP_TEST_STR", "fallback"), "value"; got != want {
			t.Fatalf("envString = %q, want %q", got, want)
		}
		t.Setenv("SCRIPT_MCP_TEST_STR", "")
		if got, want := envString("SCRIPT_MCP_TEST_STR", "fallback"), "fallback"; got != want {
			t.Fatalf("envString on empty = %q, want %q", got, want)
		}
		if got, want := envString("SCRIPT_MCP_TEST_UNSET", "fallback"), "fallback"; got != want {
			t.Fatalf("envString on unset = %q, want %q", got, want)
		}
	})

	t.Run("envDuration", func(t *testing.T) {
		t.Setenv("SCRIPT_MCP_TEST_DUR", "5s")
		got, err := envDuration("SCRIPT_MCP_TEST_DUR", time.Minute)
		if err != nil || got != 5*time.Second {
			t.Fatalf("envDuration = %v, %v; want 5s, nil", got, err)
		}

		t.Setenv("SCRIPT_MCP_TEST_DUR", "bogus")
		got, err = envDuration("SCRIPT_MCP_TEST_DUR", time.Minute)
		if err == nil {
			t.Fatal("envDuration on invalid value: want error, got nil")
		}
		if got != time.Minute {
			t.Fatalf("envDuration on invalid value = %v, want fallback %v", got, time.Minute)
		}

		t.Setenv("SCRIPT_MCP_TEST_DUR", "")
		got, err = envDuration("SCRIPT_MCP_TEST_DUR", time.Minute)
		if err != nil || got != time.Minute {
			t.Fatalf("envDuration on empty = %v, %v; want fallback, nil", got, err)
		}
	})

	t.Run("envBool", func(t *testing.T) {
		t.Setenv("SCRIPT_MCP_TEST_BOOL", "true")
		got, err := envBool("SCRIPT_MCP_TEST_BOOL", false)
		if err != nil || !got {
			t.Fatalf("envBool = %v, %v; want true, nil", got, err)
		}

		t.Setenv("SCRIPT_MCP_TEST_BOOL", "not-a-bool")
		got, err = envBool("SCRIPT_MCP_TEST_BOOL", true)
		if err == nil {
			t.Fatal("envBool on invalid value: want error, got nil")
		}
		if !got {
			t.Fatalf("envBool on invalid value = %v, want fallback true", got)
		}

		t.Setenv("SCRIPT_MCP_TEST_BOOL", "")
		got, err = envBool("SCRIPT_MCP_TEST_BOOL", true)
		if err != nil || !got {
			t.Fatalf("envBool on empty = %v, %v; want fallback, nil", got, err)
		}
	})
}

func TestScanToolsDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "good", "#!/bin/sh\necho '{}'\n", true)
	writeFile(t, dir, "noexec", "#!/bin/sh\necho '{}'\n", false)
	writeFile(t, dir, ".hidden", "#!/bin/sh\necho '{}'\n", true)
	writeFile(t, dir, "bad name!", "#!/bin/sh\necho '{}'\n", true)
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlinks are followed: a symlink to an executable is a valid tool.
	if err := os.Symlink(filepath.Join(dir, "good"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}

	tools, err := scanToolsDir(context.Background(), dir, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if want := []string{"good", "linked"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("scanToolsDir names = %v, want %v", names, want)
	}
}

func TestScanToolsDirMissing(t *testing.T) {
	_, err := scanToolsDir(context.Background(), filepath.Join(t.TempDir(), "missing"), quietLogger())
	if err == nil {
		t.Fatal("scanToolsDir on missing dir: want error, got nil")
	}
}

func TestDiscover(t *testing.T) {
	ctx := context.Background()

	t.Run("ok", func(t *testing.T) {
		tool, ok := discoverScript(ctx, "testdata/tools/echo", "echo", quietLogger())
		if !ok {
			t.Fatal("discoverScript(echo) = ok=false, want true")
		}
		if tool.Description == "" {
			t.Error("discoverScript(echo): description is empty")
		}
		var in map[string]any
		if err := json.Unmarshal(tool.InputSchema, &in); err != nil || in["type"] != "object" {
			t.Errorf("inputSchema = %s, %v; want object schema", tool.InputSchema, err)
		}
		if len(tool.OutputSchema) == 0 {
			t.Error("outputSchema is empty")
		}
	})

	t.Run("default input schema", func(t *testing.T) {
		tool, ok := discoverScript(ctx, "testdata/tools/slow", "slow", quietLogger())
		if !ok {
			t.Fatal("discoverScript(slow) = ok=false, want true")
		}
		if string(tool.InputSchema) != defaultInputSchema {
			t.Errorf("inputSchema = %s, want %s", tool.InputSchema, defaultInputSchema)
		}
		if len(tool.OutputSchema) != 0 {
			t.Errorf("outputSchema = %s, want empty", tool.OutputSchema)
		}
	})

	t.Run("non-zero exit", func(t *testing.T) {
		if _, ok := discoverScript(ctx, "testdata/tools/broken", "broken", quietLogger()); ok {
			t.Fatal("discoverScript(broken) = ok=true, want false")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "hangs", "#!/bin/sh\nif [ \"$1\" = discover ]; then sleep 30; fi\n", true)
		if _, ok := discoverScript(ctx, filepath.Join(dir, "hangs"), "hangs", quietLogger()); ok {
			t.Fatal("discoverScript(hangs) = ok=true, want false")
		}
	})

	t.Run("invalid json and invalid schema are skipped", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "badjson", "#!/bin/sh\nif [ \"$1\" = discover ]; then echo 'not json'; fi\n", true)
		writeFile(t, dir, "badschema", "#!/bin/sh\nif [ \"$1\" = discover ]; then echo '{\"inputSchema\":5}'; fi\n", true)
		writeFile(t, dir, "emptyschema", "#!/bin/sh\nif [ \"$1\" = discover ]; then echo '{\"inputSchema\":{\"type\":\"bogus\"},\"outputSchema\":1}'; fi\n", true)
		writeFile(t, dir, "badout", "#!/bin/sh\nif [ \"$1\" = discover ]; then echo '{\"outputSchema\":{\"type\":\"bogus\"}}'; fi\n", true)
		tools, err := scanToolsDir(ctx, dir, quietLogger())
		if err != nil {
			t.Fatal(err)
		}
		if len(tools) != 0 {
			t.Fatalf("scanToolsDir = %v, want no tools", tools)
		}
	})

	t.Run("non-object input schema is skipped (SDK would panic)", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "array", "#!/bin/sh\nif [ \"$1\" = discover ]; then echo '{\"inputSchema\":{\"type\":\"array\"}}'; fi\n", true)
		writeFile(t, dir, "notype", "#!/bin/sh\nif [ \"$1\" = discover ]; then echo '{\"inputSchema\":{\"properties\":{}}}'; fi\n", true)
		if _, ok := discoverScript(ctx, "testdata/tools/nonobjectschema", "nonobjectschema", quietLogger()); ok {
			t.Fatal("discoverScript(nonobjectschema) = ok=true, want false")
		}
		tools, err := scanToolsDir(ctx, dir, quietLogger())
		if err != nil {
			t.Fatal(err)
		}
		if len(tools) != 0 {
			t.Fatalf("scanToolsDir = %v, want no tools", tools)
		}
	})
}

func TestInvokeScript(t *testing.T) {
	ctx := context.Background()
	echoPath := "testdata/tools/echo"

	t.Run("success", func(t *testing.T) {
		res, err := invokeScript(ctx, echoPath, json.RawMessage(`{"message":"hi"}`), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != 0 || res.Timeout {
			t.Fatalf("invokeScript = %+v; want exit 0, no timeout", res)
		}
		var out map[string]any
		if err := json.Unmarshal(res.Stdout, &out); err != nil || out["message"] != "hi" {
			t.Fatalf("stdout = %q, %v; want {\"message\":\"hi\"}", res.Stdout, err)
		}
	})

	t.Run("arguments piped raw to stdin", func(t *testing.T) {
		args := json.RawMessage(`{"message":"hi","n": 100000000000000000000}`)
		res, err := invokeScript(ctx, "testdata/tools/rawcat", args, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if string(res.Stdout) != string(args) {
			t.Fatalf("stdout = %q, want the raw argument bytes %q", res.Stdout, args)
		}
	})

	t.Run("non-json stdout still succeeds at exec level", func(t *testing.T) {
		res, err := invokeScript(ctx, "testdata/tools/badjson", nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("exit code = %d, want 0", res.ExitCode)
		}
		if string(res.Stdout) != "this is not json\n" {
			t.Fatalf("stdout = %q, want 'this is not json\\n'", res.Stdout)
		}
	})

	t.Run("non-zero exit", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "failing", "#!/bin/sh\necho 'oops' >&2\nexit 3\n", true)
		res, err := invokeScript(ctx, filepath.Join(dir, "failing"), nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != 3 {
			t.Fatalf("exit code = %d, want 3", res.ExitCode)
		}
		if string(res.Stderr) != "oops\n" {
			t.Fatalf("stderr = %q, want 'oops\\n'", res.Stderr)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		res, err := invokeScript(ctx, "testdata/tools/slow", nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Timeout {
			t.Fatalf("invokeScript(slow, 1s) = %+v; want Timeout=true", res)
		}
	})

	t.Run("cancel is an error, not a success with partial output", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		go func() {
			time.Sleep(200 * time.Millisecond)
			cancel()
		}()
		res, err := invokeScript(cctx, "testdata/tools/slow", nil, 30*time.Second)
		if err == nil {
			t.Fatalf("invokeScript cancelled = res=%+v, err=nil; want error and nil result", res)
		}
		if res != nil {
			t.Fatalf("invokeScript cancelled = res=%+v; want nil result", res)
		}
	})
}

func TestValidateOutput(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"message":{"type":"string"}},"required":["message"]}`)

	if err := validateOutput(json.RawMessage(`{"message":"hi"}`), schema); err != nil {
		t.Fatalf("validateOutput(hi) = %v, want nil", err)
	}
	if err := validateOutput(json.RawMessage(`{"other":1}`), schema); err == nil {
		t.Fatal("validateOutput(other) = nil, want error")
	}
	if err := validateOutput(json.RawMessage(`"not an object"`), schema); err == nil {
		t.Fatal("validateOutput(string) = nil, want error")
	}

	badSchema := json.RawMessage(`{"type":"bogus"}`)
	if err := validateOutput(json.RawMessage(`{}`), badSchema); err == nil {
		t.Fatal("validateOutput with bogus schema = nil, want error")
	}

	// Large integers must validate as integers without float64 rounding.
	intSchema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}`)
	big := json.RawMessage(`{"n":123456789012345678901234567890}`)
	if err := validateOutput(big, intSchema); err != nil {
		t.Fatalf("validateOutput(big int) = %v, want nil", err)
	}
}
