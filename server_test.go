package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newTestSetup builds a scriptServer over dir, an httptest server exposing it
// at /mcp, and a connected SDK client session.
func newTestSetup(t *testing.T, dir string, timeout time.Duration) (*scriptServer, *httptest.Server, *mcp.ClientSession) {
	t.Helper()
	s := newScriptServer(dir, timeout, quietLogger())
	if _, err := s.syncTools(context.Background()); err != nil {
		t.Fatal(err)
	}

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.syncOnToolsList(mcpHandler))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "script-mcp-test", Version: "0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return s, ts, session
}

func copyTestDataTool(t *testing.T, dir, name string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata/tools", name))
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, name)
	if err := os.WriteFile(dst, src, 0o755); err != nil {
		t.Fatal(err)
	}
}

func toolNames(tools []*mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestServerToolsList(t *testing.T) {
	_, _, session := newTestSetup(t, "testdata/tools", time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := toolNames(res.Tools)
	for _, want := range []string{"echo", "foobar", "badjson", "slow", "rawcat"} {
		if !contains(names, want) {
			t.Errorf("tools/list missing %q; got %v", want, names)
		}
	}
	for _, unwanted := range []string{"broken", "nonobjectschema"} {
		if contains(names, unwanted) {
			t.Errorf("tools/list includes %q; got %v", unwanted, names)
		}
	}
	for _, tool := range res.Tools {
		if tool.Name == "echo" {
			if tool.Description == "" {
				t.Error("echo tool has empty description")
			}
			if tool.InputSchema == nil || tool.OutputSchema == nil {
				t.Errorf("echo tool schemas: input=%v output=%v", tool.InputSchema, tool.OutputSchema)
			}
		}
		if tool.Name == "slow" && tool.OutputSchema != nil {
			t.Errorf("slow tool should have no output schema, got %v", tool.OutputSchema)
		}
	}
}

func TestServerToolsListEmptyDir(t *testing.T) {
	_, _, session := newTestSetup(t, t.TempDir(), time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(res.Tools); n != 0 {
		t.Fatalf("tools/list returned %d tools, want 0", n)
	}
}

func TestServerToolsListSync(t *testing.T) {
	dir := t.TempDir()
	copyTestDataTool(t, dir, "echo")
	_, _, session := newTestSetup(t, dir, time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(res.Tools); len(got) != 1 || got[0] != "echo" {
		t.Fatalf("initial tools/list = %v, want [echo]", got)
	}

	// A newly added script shows up on the next tools/list.
	copyTestDataTool(t, dir, "foobar")
	res, err = session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(res.Tools); !contains(got, "foobar") {
		t.Fatalf("tools/list after add = %v, want foobar present", got)
	}

	// A removed script disappears on the next tools/list.
	if err := os.Remove(filepath.Join(dir, "foobar")); err != nil {
		t.Fatal(err)
	}
	res, err = session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(res.Tools); contains(got, "foobar") {
		t.Fatalf("tools/list after remove = %v, want foobar gone", got)
	}
}

func TestServerCallEcho(t *testing.T) {
	_, _, session := newTestSetup(t, "testdata/tools", time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"message": "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error result: %+v", res.Content)
	}
	if len(res.Content) != 1 {
		t.Fatalf("content = %+v, want one text element", res.Content)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	if want := `{"message":"hi"}`; text.Text != want {
		t.Fatalf("text = %q, want %q", text.Text, want)
	}
	structured, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structuredContent = %T (%v), want object", res.StructuredContent, res.StructuredContent)
	}
	if structured["message"] != "hi" {
		t.Fatalf("structuredContent = %v, want {message: hi}", structured)
	}
}

func TestServerCallPreservesNumbers(t *testing.T) {
	dir := t.TempDir()
	copyTestDataTool(t, dir, "rawcat")
	_, _, session := newTestSetup(t, dir, time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "rawcat",
		Arguments: map[string]any{"message": "x", "big": json.Number("123456789012345678901234567890")},
	})
	if err != nil {
		t.Fatal(err)
	}
	structured, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structuredContent = %T, want object", res.StructuredContent)
	}
	// A float64 would round this value; json.Number must preserve the digits.
	if got, want := fmt.Sprint(structured["big"]), "123456789012345678901234567890"; got != want {
		t.Fatalf("structuredContent[big] = %v, want %v", got, want)
	}
}

func TestServerCallBadJSON(t *testing.T) {
	_, _, session := newTestSetup(t, "testdata/tools", time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "badjson", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("badjson call: want IsError=true, got false")
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "not valid JSON") {
		t.Fatalf("content = %+v, want parse error text", res.Content)
	}
}

func TestServerCallUnknownTool(t *testing.T) {
	_, _, session := newTestSetup(t, "testdata/tools", time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "nonexistent", Arguments: map[string]any{}})
	if err == nil {
		t.Fatal("unknown tool call: want error, got nil")
	}
}

func TestServerCallTimeout(t *testing.T) {
	_, _, session := newTestSetup(t, "testdata/tools", time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "slow", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("slow call: want IsError=true, got false")
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "timed out") {
		t.Fatalf("content = %+v, want timeout text", res.Content)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Fatalf("slow call returned after %s; timeout not enforced", elapsed)
	}
}

func TestRawHTTPGolden(t *testing.T) {
	dir := t.TempDir()
	copyTestDataTool(t, dir, "echo")
	copyTestDataTool(t, dir, "foobar")
	_, ts, _ := newTestSetup(t, dir, time.Second)
	endpoint := ts.URL + "/mcp"

	post := func(t *testing.T, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}

	t.Run("invalid json", func(t *testing.T) {
		res := post(t, `{not json`)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", res.StatusCode)
		}
		var body map[string]any
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		errObj, ok := body["error"].(map[string]any)
		if !ok || errObj["code"].(float64) != -32700 {
			t.Fatalf("body = %v, want parse error -32700", body)
		}
	})

	t.Run("notification", func(t *testing.T) {
		res := post(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		if res.StatusCode != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", res.StatusCode)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(res.Body); err != nil {
			t.Fatal(err)
		}
		if buf.Len() != 0 {
			t.Fatalf("body = %q, want empty", buf.String())
		}
	})

	t.Run("get method not allowed", func(t *testing.T) {
		res, err := http.Get(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", res.StatusCode)
		}
		if allow := res.Header.Get("Allow"); allow != http.MethodPost {
			t.Fatalf("Allow header = %q, want POST", allow)
		}
	})

	t.Run("tools list without initialize", func(t *testing.T) {
		res := post(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", res.StatusCode)
		}
		var body struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range body.Result.Tools {
			names = append(names, tool.Name)
		}
		if !contains(names, "echo") || !contains(names, "foobar") {
			t.Fatalf("tools = %v, want echo and foobar", names)
		}
	})

	t.Run("body too large", func(t *testing.T) {
		old := maxRequestBody
		maxRequestBody = 16
		t.Cleanup(func() { maxRequestBody = old })
		res := post(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"padding":"xxxxxxxxxxxxxxxxxxxx"}}`)
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", res.StatusCode)
		}
	})
}

func TestWantsToolSync(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, true},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"note":"tools/list"}}}`, false},
		{`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`, false},
		{`{"jsonrpc":"2.0","id":1,"method":"initialize"}`, false},
		{`not json`, false},
		{`[1,2,3]`, false},
	}
	for _, c := range cases {
		if got := wantsToolSync([]byte(c.body)); got != c.want {
			t.Errorf("wantsToolSync(%s) = %v, want %v", c.body, got, c.want)
		}
	}
}

func TestShutdownAbortsInFlightCall(t *testing.T) {
	s, _, session := newTestSetup(t, "testdata/tools", 30*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	type callResult struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan callResult, 1)
	go func() {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "slow", Arguments: map[string]any{}})
		done <- callResult{res, err}
	}()

	// Let the call get in flight, then simulate server shutdown.
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	s.shutdown()

	select {
	case cr := <-done:
		if cr.err != nil {
			t.Fatalf("call returned error: %v", cr.err)
		}
		if !cr.res.IsError {
			t.Fatalf("call after shutdown: want IsError=true, got %+v", cr.res.Content)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("call took %s to abort after shutdown; want prompt", elapsed)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("in-flight call did not abort after shutdown")
	}
}
