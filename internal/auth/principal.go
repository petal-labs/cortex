// Package auth implements OAuth 2.1 Resource Server (MCP Authorization spec / RFC 9728)
// and static Bearer token authentication for Cortex's remote HTTP/SSE transports.
package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrMissingToken indicates no Bearer token was supplied in the Authorization header.
	ErrMissingToken = errors.New("missing bearer token")

	// ErrInvalidToken indicates the supplied Bearer token failed verification.
	ErrInvalidToken = errors.New("invalid bearer token")

	// ErrInsufficientScope indicates the token is valid but lacks required scope or namespace permissions.
	ErrInsufficientScope = errors.New("insufficient scope")
)

// InsufficientScopeError wraps ErrInsufficientScope with the required scopes so
// HTTP middleware can return an RFC 6750 WWW-Authenticate header.
type InsufficientScopeError struct {
	RequiredScopes []string
	Description    string
}

func (e *InsufficientScopeError) Error() string {
	if e.Description != "" {
		return e.Description
	}
	if len(e.RequiredScopes) > 0 {
		return fmt.Sprintf("insufficient scope: requires %s", strings.Join(e.RequiredScopes, " "))
	}
	return ErrInsufficientScope.Error()
}

func (e *InsufficientScopeError) Unwrap() error {
	return ErrInsufficientScope
}

// Principal represents an authenticated caller attached to a request context.
type Principal struct {
	// Subject identifies the caller (JWT "sub" or static token name).
	Subject string

	// AuthMethod indicates how the caller authenticated ("oauth2", "introspection", "static_token").
	AuthMethod string

	// Issuer is the OAuth2 issuer URL when authenticated via OAuth2/introspection.
	Issuer string

	// Scopes lists OAuth2 scopes granted to this caller.
	Scopes []string

	// NamespaceScoped is true when the credential carries explicit namespace restrictions.
	// When false, the caller inherits server-level namespace rules.
	NamespaceScoped bool

	// AllowedNamespaces lists the namespaces this caller may access when NamespaceScoped is true.
	AllowedNamespaces []string

	// Claims holds raw JWT or introspection claims when available.
	Claims map[string]any
}

// AllowsNamespace reports whether this principal is authorized to access ns.
// If the principal is not namespace-scoped, it returns true (deferring to server-level rules).
func (p *Principal) AllowsNamespace(ns string) bool {
	if p == nil || !p.NamespaceScoped {
		return true
	}
	for _, allowed := range p.AllowedNamespaces {
		if allowed == ns || allowed == "*" {
			return true
		}
	}
	return false
}

// HasScope reports whether this principal holds the given OAuth2 scope.
func (p *Principal) HasScope(scope string) bool {
	if p == nil {
		return false
	}
	for _, s := range p.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// Authenticator validates a raw Bearer token and returns the authenticated Principal.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (*Principal, error)
}

type principalContextKey struct{}

// WithPrincipal returns a copy of ctx carrying the authenticated Principal.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext retrieves the authenticated Principal from ctx, if present.
func PrincipalFromContext(ctx context.Context) (*Principal, bool) {
	if ctx == nil {
		return nil, false
	}
	p, ok := ctx.Value(principalContextKey{}).(*Principal)
	return p, ok && p != nil
}
