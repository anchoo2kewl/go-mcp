package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type userKey struct{}

type greetIn struct {
	Name string `json:"name" jsonschema:"who to greet"`
	Loud bool   `json:"loud,omitempty"`
}

type greeting struct {
	Message string `json:"message"`
	User    string `json:"user"`
}

func testServer(t *testing.T) http.Handler {
	t.Helper()
	tokens := map[string][]string{"r": {ScopeRead}, "w": {ScopeRead, ScopeWrite}}
	s := New(Options{
		Name: "demo", Version: "1.2.3", Instructions: "Start with greet.",
		AllowedOrigins: []string{"https://app.example"},
		Authenticate: func(r *http.Request) (context.Context, Principal, error) {
			tok, ok := BearerToken(r)
			if !ok {
				return nil, Principal{}, Unauthorized("send a bearer token")
			}
			if tok == "banned" {
				return nil, Principal{}, Forbidden("account disabled")
			}
			scopes, ok := tokens[tok]
			if !ok {
				return nil, Principal{}, errors.New("unknown token")
			}
			return context.WithValue(r.Context(), userKey{}, "user-"+tok), Principal{Subject: tok, Scopes: scopes}, nil
		},
	})
	Register(s, Tool{Name: "greet", Description: "Say hello."}, func(ctx context.Context, in greetIn) (greeting, error) {
		msg := "hello " + in.Name
		if in.Loud {
			msg = strings.ToUpper(msg)
		}
		return greeting{Message: msg, User: ctx.Value(userKey{}).(string)}, nil
	})
	Register(s, Tool{Name: "list", Description: "A list."}, func(context.Context, struct{}) ([]int, error) {
		return []int{1, 2, 3}, nil
	})
	Register(s, Tool{Name: "picture", Description: "An image."}, func(context.Context, struct{}) (Result, error) {
		return Image([]byte{0x89, 'P', 'N', 'G'}, "image/png"), nil
	})
	Register(s, Tool{Name: "document", Description: "A file."}, func(context.Context, struct{}) (Result, error) {
		return Text("report.pdf (1 KB)").With(Resource("file:///report.pdf", "application/pdf", []byte("%PDF"))), nil
	})
	Register(s, Tool{Name: "save", Description: "Change something.", Write: true, Destructive: true}, func(ctx context.Context, in greetIn) (map[string]any, error) {
		if in.Name == "fail" {
			return nil, errors.New("could not save fail")
		}
		p, _ := PrincipalFrom(ctx)
		return map[string]any{"saved": in.Name, "by": p.Subject}, nil
	})
	return s.Handler()
}

func call(t *testing.T, h http.Handler, token, body string, headers ...string) (int, map[string]any, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}

func result(t *testing.T, res map[string]any) map[string]any {
	t.Helper()
	r, ok := res["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", res)
	}
	return r
}

func toolNames(t *testing.T, h http.Handler, token string) []string {
	t.Helper()
	_, res, _ := call(t, h, token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var names []string
	for _, tool := range result(t, res)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return names
}

func TestAuthentication(t *testing.T) {
	h := testServer(t)
	code, res, hdr := call(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if code != 401 || res["error"] != "send a bearer token" || !strings.Contains(hdr.Get("WWW-Authenticate"), `realm="demo"`) {
		t.Fatalf("missing token: %d %v %v", code, res, hdr)
	}
	if code, res, _ = call(t, h, "nope", `{}`); code != 401 || res["error"] != "authorization required" {
		t.Fatalf("an unexplained error must not leak: %d %v", code, res)
	}
	if code, res, _ = call(t, h, "banned", `{}`); code != 403 || res["error"] != "account disabled" {
		t.Fatalf("forbidden: %d %v", code, res)
	}
}

func TestInitializeWithoutAcceptHeader(t *testing.T) {
	h := testServer(t)
	code, res, hdr := call(t, h, "r", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}`)
	if code != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("initialize: %d %v", code, res)
	}
	r := result(t, res)
	info := r["serverInfo"].(map[string]any)
	if info["name"] != "demo" || info["version"] != "1.2.3" || r["instructions"] != "Start with greet." {
		t.Fatalf("server info: %v", r)
	}
}

func TestScopesDecideVisibleTools(t *testing.T) {
	h := testServer(t)
	if got := strings.Join(toolNames(t, h, "r"), ","); strings.Contains(got, "save") || !strings.Contains(got, "greet") {
		t.Fatalf("read token sees %s", got)
	}
	if got := strings.Join(toolNames(t, h, "w"), ","); !strings.Contains(got, "save") {
		t.Fatalf("write token sees %s", got)
	}
	_, res, _ := call(t, h, "r", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"save","arguments":{"name":"x"}}}`)
	if res["error"] == nil && result(t, res)["isError"] != true {
		t.Fatalf("read token called a write tool: %v", res)
	}
	_, res, _ = call(t, h, "w", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"save","arguments":{"name":"x"}}}`)
	if sc := result(t, res)["structuredContent"].(map[string]any); sc["saved"] != "x" || sc["by"] != "w" {
		t.Fatalf("write call: %v", res)
	}
}

func TestToolSchemasAndAnnotations(t *testing.T) {
	h := testServer(t)
	_, res, _ := call(t, h, "w", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, raw := range result(t, res)["tools"].([]any) {
		tool := raw.(map[string]any)
		ann := tool["annotations"].(map[string]any)
		switch tool["name"] {
		case "greet":
			schema := tool["inputSchema"].(map[string]any)
			props := schema["properties"].(map[string]any)
			if props["name"].(map[string]any)["description"] != "who to greet" || strings.Contains(asJSON(schema["required"]), "loud") {
				t.Fatalf("greet schema: %v", schema)
			}
			if ann["readOnlyHint"] != true {
				t.Fatalf("read tool annotations: %v", ann)
			}
		case "save":
			if ann["readOnlyHint"] != false || ann["destructiveHint"] != true {
				t.Fatalf("write tool annotations: %v", ann)
			}
		}
	}
}

func TestCallsAndContent(t *testing.T) {
	h := testServer(t)
	_, res, _ := call(t, h, "r", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"greet","arguments":{"name":"ada","loud":true}}}`)
	r := result(t, res)
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "HELLO ADA") || r["structuredContent"].(map[string]any)["user"] != "user-r" {
		t.Fatalf("greet: %v", r)
	}
	_, res, _ = call(t, h, "r", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"greet","arguments":{"name":5}}}`)
	if result(t, res)["isError"] != true {
		t.Fatalf("invalid arguments must be a tool error: %v", res)
	}
	_, res, _ = call(t, h, "r", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list","arguments":{}}}`)
	r = result(t, res)
	if r["structuredContent"] != nil || r["content"].([]any)[0].(map[string]any)["text"] != "[1,2,3]" {
		t.Fatalf("a list is sent as text only: %v", r)
	}
	_, res, _ = call(t, h, "r", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"picture","arguments":{}}}`)
	img := result(t, res)["content"].([]any)[0].(map[string]any)
	if img["type"] != "image" || img["mimeType"] != "image/png" || img["data"] != "iVBORw==" {
		t.Fatalf("image: %v", img)
	}
	_, res, _ = call(t, h, "r", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"document","arguments":{}}}`)
	blocks := result(t, res)["content"].([]any)
	doc := blocks[1].(map[string]any)["resource"].(map[string]any)
	if len(blocks) != 2 || doc["mimeType"] != "application/pdf" || doc["blob"] != "JVBERg==" || doc["uri"] != "file:///report.pdf" {
		t.Fatalf("resource: %v", blocks)
	}
	_, res, _ = call(t, h, "w", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"save","arguments":{"name":"fail"}}}`)
	r = result(t, res)
	if r["isError"] != true || !strings.Contains(asJSON(r["content"]), "could not save fail") {
		t.Fatalf("handler error: %v", r)
	}
}

func TestOriginsMethodsAndNotifications(t *testing.T) {
	h := testServer(t)
	if code, _, _ := call(t, h, "r", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Origin", "https://evil.example"); code != 403 {
		t.Fatalf("foreign origin: %d", code)
	}
	if code, _, _ := call(t, h, "r", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Origin", "https://app.example"); code != 200 {
		t.Fatalf("allowed origin: %d", code)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if rec.Code != 405 || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET: %d", rec.Code)
	}
	if code, _, _ := call(t, h, "r", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Fatalf("notification: %d", code)
	}
}

func TestRegistrationRules(t *testing.T) {
	s := New(Options{Authenticate: func(r *http.Request) (context.Context, Principal, error) { return r.Context(), Principal{}, nil }})
	Register(s, Tool{Name: "a"}, func(context.Context, struct{}) (string, error) { return "", nil })
	assertPanics(t, func() {
		Register(s, Tool{Name: "a"}, func(context.Context, struct{}) (string, error) { return "", nil })
	})
	_ = s.Handler()
	assertPanics(t, func() {
		Register(s, Tool{Name: "b"}, func(context.Context, struct{}) (string, error) { return "", nil })
	})
	if got := strings.Join(s.ToolNames(), ","); got != "a" {
		t.Fatalf("names: %s", got)
	}
}

func TestPrincipalCan(t *testing.T) {
	if !(Principal{Scopes: []string{"WRITE"}}).Can(ScopeRead) || (Principal{Scopes: []string{"read"}}).Can(ScopeWrite) {
		t.Fatal("write implies read; read does not imply write")
	}
}

func assertPanics(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected a panic")
		}
	}()
	f()
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestStatelessProtocol2026(t *testing.T) {
	h := testServer(t)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	for _, method := range []string{"server/discover", "tools/list"} {
		status, res, header := call(t, h, "r", `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{`+meta+`}}`,
			"MCP-Protocol-Version", "2026-07-28", "Mcp-Method", method)
		if status != http.StatusOK || header.Get("Mcp-Session-Id") != "" {
			t.Fatalf("%s: status %d session %q", method, status, header.Get("Mcp-Session-Id"))
		}
		text := asJSON(result(t, res))
		want := map[string]string{"server/discover": `"2026-07-28"`, "tools/list": `"greet"`}[method]
		if !strings.Contains(text, want) || strings.Contains(text, `"save"`) {
			t.Fatalf("%s: %s", method, text)
		}
	}
}
