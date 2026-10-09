// Package mcp serves an application's own API to agents over the Model
// Context Protocol.
//
// It is a thin layer over the official SDK (github.com/modelcontextprotocol/go-sdk)
// that settles the decisions every one of these apps makes the same way:
//
//   - Stateless streamable HTTP with plain JSON responses, mounted at one URL
//     next to the REST API, so Claude Code, Cursor and the rest connect with a
//     URL and a bearer token.
//   - Authentication is the application's: it maps a request to a context
//     carrying its own user identity, plus the token's scopes.
//   - Two scopes, matching go-api: tools are "read" unless registered as
//     write. A read-only token is never shown the write tools at all, so an
//     agent cannot plan around a tool it will be refused.
//   - Typed tools. Input schemas are inferred from Go structs (descriptions
//     from `jsonschema` tags), arguments are validated before the handler
//     runs, and a returned value becomes both structured and text content.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The scopes a caller can hold. They are the same strings go-api issues.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
)

// Options configures a Server.
type Options struct {
	// Name and Version identify the server to clients.
	Name    string
	Version string
	// Instructions tell an agent how to approach the tools: where to start,
	// what the units and date formats are.
	Instructions string
	// Authenticate is required. See Authenticator.
	Authenticate Authenticator
	// AllowedOrigins lists browser origins that may call the endpoint. A
	// request without an Origin header (every native client) is unaffected;
	// one with an unlisted Origin is refused, which defeats DNS rebinding
	// and drive-by requests from web pages.
	AllowedOrigins []string
	// MaxBodyBytes limits a request body. Zero means 4 MiB.
	MaxBodyBytes int64
	// Logger receives tool failures and SDK diagnostics. Nil discards them.
	Logger *slog.Logger
}

// Server holds the tool registry and serves it.
type Server struct {
	opts  Options
	mu    sync.Mutex
	tools []registration
	// Built on first use: one SDK server per scope view.
	built   bool
	reader  *sdk.Server
	writer  *sdk.Server
	handler http.Handler
}

type registration struct {
	name  string
	write bool
	add   func(*sdk.Server)
}

// New builds an empty server. Register tools, then mount Handler.
func New(opts Options) *Server {
	if opts.Name == "" {
		opts.Name = "mcp"
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.MaxBodyBytes == 0 {
		opts.MaxBodyBytes = 4 << 20
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Server{opts: opts}
}

// Tool describes one tool.
type Tool struct {
	// Name is the snake_case identifier an agent calls.
	Name string
	// Title is an optional human-readable label.
	Title string
	// Description is what an agent reads to decide whether to call it.
	Description string
	// Write marks a tool that changes data. It requires the write scope and
	// is hidden from read-only callers.
	Write bool
	// Destructive marks a write that removes or overwrites data, as opposed
	// to one that only adds. Ignored for read tools.
	Destructive bool
	// Idempotent marks a write that can be repeated with the same arguments
	// without further effect.
	Idempotent bool
}

func (t Tool) sdkTool() *sdk.Tool {
	ann := &sdk.ToolAnnotations{Title: t.Title, ReadOnlyHint: !t.Write, IdempotentHint: t.Idempotent || !t.Write}
	closed := false
	ann.OpenWorldHint = &closed
	if t.Write {
		ann.DestructiveHint = &t.Destructive
	}
	return &sdk.Tool{Name: t.Name, Title: t.Title, Description: t.Description, Annotations: ann}
}

// Handler is the signature of a typed tool. In must be a struct (or a map);
// its fields become the input schema. Use `json:",omitempty"` for optional
// fields and `jsonschema:"..."` for their descriptions. Return a Go value to
// have it sent as JSON, or a Result for images and other content.
type Handler[In, Out any] func(ctx context.Context, in In) (Out, error)

// Register adds a typed tool. It panics on a duplicate name or after the
// server has started serving, both programming errors.
func Register[In, Out any](s *Server, t Tool, h Handler[In, Out]) {
	tool := t.sdkTool()
	log := s.opts.Logger
	add := func(srv *sdk.Server) {
		sdk.AddTool(srv, tool, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
			out, err := h(ctx, in)
			if err != nil {
				log.WarnContext(ctx, "mcp tool failed", "tool", t.Name, "error", err)
				return nil, nil, err
			}
			if r, ok := any(out).(Result); ok {
				return r.toSDK(), nil, nil
			}
			b, err := jsonMarshal(out)
			if err != nil {
				return nil, nil, err
			}
			// Structured content must be an object for clients on protocol
			// versions before SEP-2106; send lists and scalars as JSON text.
			if trimmed := strings.TrimSpace(string(b)); !strings.HasPrefix(trimmed, "{") {
				return Text(trimmed).toSDK(), nil, nil
			}
			return nil, json.RawMessage(b), nil
		})
	}
	s.register(registration{name: t.Name, write: t.Write, add: add})
}

func (s *Server) register(r registration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.built {
		panic("mcp: Register called after the server started serving")
	}
	for _, existing := range s.tools {
		if existing.name == r.name {
			panic("mcp: duplicate tool " + r.name)
		}
	}
	s.tools = append(s.tools, r)
}

// ToolNames lists the registered tools, write tools included.
func (s *Server) ToolNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.tools))
	for _, t := range s.tools {
		out = append(out, t.name)
	}
	return out
}

func (s *Server) build() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.built {
		return
	}
	s.built = true
	impl := &sdk.Implementation{Name: s.opts.Name, Version: s.opts.Version}
	sopts := &sdk.ServerOptions{Instructions: s.opts.Instructions, Logger: s.opts.Logger, Capabilities: &sdk.ServerCapabilities{}}
	s.reader, s.writer = sdk.NewServer(impl, sopts), sdk.NewServer(impl, sopts)
	for _, t := range s.tools {
		t.add(s.writer)
		if !t.write {
			t.add(s.reader)
		}
	}
	stream := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		if p, ok := PrincipalFrom(r.Context()); ok && p.Can(ScopeWrite) {
			return s.writer
		}
		return s.reader
	}, &sdk.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		Logger:              s.opts.Logger,
		MaxRequestBodyBytes: s.opts.MaxBodyBytes,
		// Requests reach the app through its own reverse proxy and router,
		// and are authenticated by bearer token below; the Origin check
		// covers browsers.
		DisableLocalhostProtection: true,
	})
	s.handler = s.guard(stream)
}

// Handler serves the protocol. Mount it on any method at one path, for
// example r.Handle("/mcp", srv.Handler()).
func (s *Server) Handler() http.Handler {
	s.build()
	return s.handler
}

func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && !s.originAllowed(origin) {
			writeJSONError(w, http.StatusForbidden, "origin not allowed")
			return
		}
		if r.Method != http.MethodPost {
			// Stateless: there is no server-initiated stream to open or
			// session to end.
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "POST JSON-RPC messages to this endpoint")
			return
		}
		if s.opts.Authenticate == nil {
			writeJSONError(w, http.StatusInternalServerError, "mcp: no authenticator configured")
			return
		}
		ctx, p, err := s.opts.Authenticate(r)
		if err != nil {
			status, msg := http.StatusUnauthorized, "authorization required"
			var ae *AuthError
			if errors.As(err, &ae) {
				status, msg = ae.Status, ae.Message
			}
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+s.opts.Name+`"`)
			}
			writeJSONError(w, status, msg)
			return
		}
		if ctx == nil {
			ctx = r.Context()
		}
		r = r.WithContext(withPrincipal(ctx, p))
		// The transport requires clients to accept both JSON and SSE. Many
		// scripts and older clients send neither; answer them in JSON rather
		// than refusing a request we can serve.
		if accept := r.Header.Get("Accept"); accept == "" || accept == "*/*" {
			r.Header.Set("Accept", "application/json, text/event-stream")
		}
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) originAllowed(origin string) bool {
	origin = strings.TrimRight(origin, "/")
	for _, allowed := range s.opts.AllowedOrigins {
		if strings.EqualFold(origin, strings.TrimRight(allowed, "/")) {
			return true
		}
	}
	return false
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := jsonMarshal(map[string]string{"error": msg})
	_, _ = w.Write(append(b, '\n'))
}
