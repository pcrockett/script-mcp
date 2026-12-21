package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// scriptServer owns the mcp.Server and keeps its tool list in sync with the
// tools directory.
type scriptServer struct {
	server  *mcp.Server
	logger  *slog.Logger
	dir     string
	timeout time.Duration

	// bgCtx is cancelled on shutdown to abort in-flight tool calls.
	bgCtx    context.Context
	bgCancel context.CancelFunc

	mu         sync.Mutex
	registered map[string]scriptTool
}

func newScriptServer(dir string, timeout time.Duration, logger *slog.Logger) *scriptServer {
	server := mcp.NewServer(
		&mcp.Implementation{Name: "script-mcp", Version: version},
		&mcp.ServerOptions{
			Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
			Logger:       logger,
		},
	)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &scriptServer{
		server:     server,
		logger:     logger,
		dir:        dir,
		timeout:    timeout,
		bgCtx:      bgCtx,
		bgCancel:   bgCancel,
		registered: make(map[string]scriptTool),
	}
}

// shutdown aborts all in-flight tool calls.
func (s *scriptServer) shutdown() {
	s.bgCancel()
}

// syncTools reconciles the registered tools with the current contents of the
// tools directory. It returns the names of the tools registered afterwards.
func (s *scriptServer) syncTools(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	found, err := scanToolsDir(ctx, s.dir, s.logger)
	if err != nil {
		return nil, err
	}
	scan := make(map[string]scriptTool, len(found))
	for _, t := range found {
		scan[t.Name] = t
	}

	var removed []string
	for name := range s.registered {
		if _, ok := scan[name]; !ok {
			removed = append(removed, name)
		}
	}

	for name, tool := range scan {
		if old, ok := s.registered[name]; ok && sameScriptTool(old, tool) {
			continue
		}
		s.server.AddTool(mcpTool(&tool), s.toolHandler(tool))
		s.registered[name] = tool
	}
	if len(removed) > 0 {
		s.server.RemoveTools(removed...)
		for _, name := range removed {
			delete(s.registered, name)
		}
	}

	names := make([]string, 0, len(s.registered))
	for name := range s.registered {
		names = append(names, name)
	}
	return names, nil
}

func sameScriptTool(a, b scriptTool) bool {
	return a.Name == b.Name &&
		a.Path == b.Path &&
		a.Description == b.Description &&
		bytes.Equal(a.InputSchema, b.InputSchema) &&
		bytes.Equal(a.OutputSchema, b.OutputSchema)
}

func mcpTool(t *scriptTool) *mcp.Tool {
	tool := &mcp.Tool{
		Name:        t.Name,
		Description: t.Description,
		InputSchema: t.InputSchema,
	}
	if len(t.OutputSchema) > 0 {
		tool.OutputSchema = t.OutputSchema
	}
	return tool
}

// toolHandler returns the handler for one script tool.
func (s *scriptServer) toolHandler(t scriptTool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := bytes.TrimSpace(req.Params.Arguments)
		if len(args) == 0 || bytes.Equal(args, []byte("null")) {
			args = []byte("{}")
		}

		// Abort the call if the server is shutting down, not just if the
		// client went away.
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(s.bgCtx, cancel)
		defer func() { stop(); cancel() }()

		res, err := invokeScript(ctx, t.Path, args, s.timeout)
		if err != nil {
			return errorResult(fmt.Sprintf("script failed: %v", err)), nil
		}
		if res.Timeout {
			return errorResult(fmt.Sprintf("script timed out after %s", s.timeout)), nil
		}
		if res.ExitCode != 0 {
			msg := fmt.Sprintf("script exited with code %d", res.ExitCode)
			if stderr := strings.TrimSpace(string(res.Stderr)); stderr != "" {
				msg += "\n" + stderr
			}
			return errorResult(msg), nil
		}

		stdout := bytes.TrimSpace(res.Stdout)
		if !json.Valid(stdout) {
			return errorResult(fmt.Sprintf("script stdout is not valid JSON\nstdout:\n%s", stdout)), nil
		}
		if len(t.OutputSchema) > 0 {
			if err := validateOutput(stdout, t.OutputSchema); err != nil {
				return errorResult(fmt.Sprintf("script stdout does not conform to its outputSchema: %v\nstdout:\n%s", err, stdout)), nil
			}
		}

		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(stdout)}},
			StructuredContent: json.RawMessage(stdout),
		}, nil
	}
}

// validateOutput checks raw JSON stdout against the declared output schema.
// The instance is decoded the plain way (numbers as float64), which is what
// jsonschema.Validate expects; large integers still classify as "integer"
// because large float64 values are integral, and the exact bytes are what get
// returned to the client as structuredContent.
func validateOutput(stdout, schemaRaw json.RawMessage) error {
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		return err
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(stdout, &parsed); err != nil {
		return err
	}
	return resolved.Validate(parsed)
}

func errorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: true,
	}
}

// maxRequestBody bounds POST bodies read by the middleware. A var so tests
// can shrink it.
var maxRequestBody int64 = 16 << 20

// wantsToolSync reports whether a JSON-RPC request body is a tools/list
// request, parsed structurally rather than by substring so that e.g. a tool
// argument containing the string "tools/list" does not trigger a re-scan.
func wantsToolSync(body []byte) bool {
	var msg struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		return false
	}
	return msg.Method == "tools/list"
}

// syncOnToolsList wraps the MCP HTTP handler so that every POST body is
// inspected for a tools/list request, triggering a tools dir re-scan before
// the request is handled. The body is restored afterwards.
func (s *scriptServer) syncOnToolsList(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
			r.Body.Close()
			if err != nil {
				http.Error(w, "failed to read request body", http.StatusBadRequest)
				return
			}
			if int64(len(body)) > maxRequestBody {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			if !json.Valid(body) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error: request body is not valid JSON"}}`)
				return
			}
			if wantsToolSync(body) {
				// Detach from the request context so an aborted request cannot
				// leave the tool set half-synced.
				if _, err := s.syncTools(context.Background()); err != nil {
					s.logger.Warn("tools dir sync failed", "dir", s.dir, "err", err)
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		next.ServeHTTP(w, r)
	})
}
