package mcp

import (
	"context"
	"net/http"
	"strings"
)

// Authenticator identifies the caller of one request.
//
// It returns a context carrying the application's own identity — under the
// application's own context key, so tool handlers can call the same helpers
// the REST handlers use — and the Principal whose scopes decide which tools
// the caller sees. Return an *AuthError to choose the status and message;
// any other error is a 401.
type Authenticator func(r *http.Request) (context.Context, Principal, error)

// Principal is the authenticated caller as the MCP layer sees it.
type Principal struct {
	// Subject identifies the caller in logs, e.g. a user id.
	Subject string
	// Scopes the credential carries: "read", "write" or both.
	Scopes []string
}

// Can reports whether the caller holds a scope. Write implies read.
func (p Principal) Can(scope string) bool {
	for _, got := range p.Scopes {
		got = strings.ToLower(strings.TrimSpace(got))
		if got == scope || (scope == ScopeRead && got == ScopeWrite) {
			return true
		}
	}
	return false
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the caller inside a tool handler.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// AuthError is an authentication failure with the response to send.
type AuthError struct {
	Status  int
	Message string
}

func (e *AuthError) Error() string { return e.Message }

// Unauthorized builds a 401 failure.
func Unauthorized(msg string) error {
	return &AuthError{Status: http.StatusUnauthorized, Message: msg}
}

// Forbidden builds a 403 failure, for a valid credential that may not use
// this endpoint.
func Forbidden(msg string) error {
	return &AuthError{Status: http.StatusForbidden, Message: msg}
}

// BearerToken extracts the credential from "Authorization: Bearer <token>".
func BearerToken(r *http.Request) (string, bool) {
	scheme, credential, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	credential = strings.TrimSpace(credential)
	if !ok || !strings.EqualFold(scheme, "Bearer") || credential == "" {
		return "", false
	}
	return credential, true
}
