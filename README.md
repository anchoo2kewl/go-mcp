# go-mcp

Serve your Go app's own data to agents over the [Model Context Protocol](https://modelcontextprotocol.io) — one URL, one bearer token, typed tools.

A thin layer over the official SDK, [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk), that settles the choices every app in this family makes the same way. It pairs with [go-api](https://github.com/anchoo2kewl/go-api): go-api issues the `read` / `write` tokens, go-mcp decides which tools each token may see.

## Features

- **Stateless streamable HTTP, JSON responses.** Mount it next to your REST API (`/mcp`); no session store, no long-lived streams, works behind any proxy and on any number of replicas.
- **Your authentication.** You map a request to a context carrying your own user identity, so tools call the same helpers your REST handlers do.
- **Two scopes, enforced by visibility.** Tools are read-only unless registered with `Write: true`. A read-only token never sees the write tools, so an agent cannot plan around a tool it would be refused. Write implies read.
- **Typed tools.** Input schemas are inferred from Go structs (`jsonschema` tags become descriptions; `omitempty` makes a field optional), arguments are validated before your handler runs, and returned values become structured and text content.
- **Correct annotations.** `readOnlyHint`, `destructiveHint`, `idempotentHint` and `openWorldHint` are derived from how a tool is registered.
- **Lenient where it is safe.** Clients that omit the `Accept` header (curl, older SDKs) get JSON instead of a 400. Browser requests from unlisted origins are refused.

## Install

```
go get github.com/anchoo2kewl/go-mcp
```

## Usage

```go
srv := mcp.New(mcp.Options{
	Name:           "lifeai",
	Version:        version.Version,
	Instructions:   "Start with get_health_summary. Dates are YYYY-MM-DD in the person's timezone.",
	AllowedOrigins: []string{"https://lifeai.cc"},
	Authenticate: func(r *http.Request) (context.Context, mcp.Principal, error) {
		token, ok := mcp.BearerToken(r)
		if !ok {
			return nil, mcp.Principal{}, mcp.Unauthorized("send Authorization: Bearer <API token>")
		}
		userID, record, err := tokens.Authenticate(r.Context(), token, http.MethodGet) // go-api
		if err != nil {
			return nil, mcp.Principal{}, mcp.Unauthorized(api.PublicMessage(err))
		}
		ctx := context.WithValue(r.Context(), userIDKey, userID)
		return ctx, mcp.Principal{Subject: strconv.FormatInt(userID, 10), Scopes: record.Scopes}, nil
	},
})

type dayIn struct {
	Date string `json:"date,omitempty" jsonschema:"YYYY-MM-DD; default today"`
}

mcp.Register(srv, mcp.Tool{Name: "get_day", Description: "Everything logged on one date."},
	func(ctx context.Context, in dayIn) (Day, error) {
		return loadDay(ctx, userIDFrom(ctx), in.Date)
	})

mcp.Register(srv, mcp.Tool{Name: "log_meal", Description: "Log a meal.", Write: true},
	func(ctx context.Context, in mealIn) (Meal, error) { ... })

router.Handle("/mcp", srv.Handler())
```

Return `mcp.Image(bytes, "image/png")`, `mcp.Resource("file:///report.pdf", "application/pdf", bytes)`, `mcp.Text("...")` or a combination with `.With(...)` when a tool's output is not one JSON value. A returned `error` reaches the agent as a tool error (`isError: true`) it can read and correct; protocol errors are reserved for malformed requests.

Connecting a client:

```
claude mcp add --transport http lifeai https://lifeai.cc/mcp --header "Authorization: Bearer lai_…"
```

## Design notes

- **Why stateless.** Every tool here is a request/response over the app's own database. Sessions would add a store and sticky routing for no capability the tools use; the protocol is moving the same way (SEP-2567).
- **Why hide write tools instead of refusing them.** A refusal costs the agent a round trip and a plan. Two tool lists, built once, cost nothing per request.
- **Why lists are sent as text.** Structured content must be a JSON object for clients on protocol versions before SEP-2106, so a slice or scalar is returned as JSON text only.

## License

MIT
