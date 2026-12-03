package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// CompositeAuthenticator combines static Bearer token verification and OAuth 2.1 verification.
type CompositeAuthenticator struct {
	realm        string
	staticTokens *StaticTokenAuthenticator
	oauth2       *OAuth2Authenticator
	oauth2Cfg    *OAuth2Config
}

// New builds an authenticator from cfg.
// Returns (nil, false, nil) when authentication is disabled and the configured
// static token environment variable (default MCP_AUTH_TOKEN) is unset.
func New(cfg *Config) (*CompositeAuthenticator, bool, error) {
	if cfg == nil {
		cfg = &Config{}
	}

	envVar := strings.TrimSpace(cfg.Tokens.EnvVar)
	if envVar == "" {
		envVar = DefaultTokenEnvVar
	}
	hasImplicitEnvToken := os.Getenv(envVar) != ""

	explicitlyEnabled := cfg.Enabled || cfg.OAuth2.Enabled || cfg.Tokens.Enabled
	if !explicitlyEnabled && !hasImplicitEnvToken {
		return nil, false, nil
	}

	var (
		staticAuth *StaticTokenAuthenticator
		oauthAuth  *OAuth2Authenticator
		oauthCfg   *OAuth2Config
		err        error
	)

	if cfg.Tokens.Enabled {
		staticAuth, err = NewStaticTokenAuthenticator(&cfg.Tokens, false)
		if err != nil {
			return nil, false, err
		}
	} else if hasImplicitEnvToken {
		staticAuth, err = NewStaticTokenAuthenticator(&cfg.Tokens, true)
		if err != nil {
			return nil, false, err
		}
	}

	if cfg.OAuth2.Enabled {
		oauthAuth, err = NewOAuth2Authenticator(&cfg.OAuth2)
		if err != nil {
			return nil, false, err
		}
		cfgCopy := cfg.OAuth2
		oauthCfg = &cfgCopy
	}

	if staticAuth == nil && oauthAuth == nil {
		return nil, false, fmt.Errorf("authentication is enabled, but no authentication mechanism (oauth2 or static tokens) is configured")
	}

	realm := strings.TrimSpace(cfg.Realm)
	if realm == "" {
		realm = DefaultRealm
	}

	return &CompositeAuthenticator{
		realm:        realm,
		staticTokens: staticAuth,
		oauth2:       oauthAuth,
		oauth2Cfg:    oauthCfg,
	}, true, nil
}

// OAuth2Enabled reports whether OAuth 2.1 Resource Server authentication is active.
func (c *CompositeAuthenticator) OAuth2Enabled() bool {
	return c != nil && c.oauth2 != nil && c.oauth2Cfg != nil
}

// StaticTokensEnabled reports whether static Bearer token authentication is active.
func (c *CompositeAuthenticator) StaticTokensEnabled() bool {
	return c != nil && c.staticTokens != nil
}

// OAuth2Config returns the active OAuth2 configuration, or nil if OAuth2 is disabled.
func (c *CompositeAuthenticator) OAuth2Config() *OAuth2Config {
	if c == nil {
		return nil
	}
	return c.oauth2Cfg
}

// Realm returns the WWW-Authenticate realm used for non-OAuth2 Bearer challenges.
func (c *CompositeAuthenticator) Realm() string {
	if c == nil || c.realm == "" {
		return DefaultRealm
	}
	return c.realm
}

// SetHTTPClient overrides the HTTP client used by the underlying OAuth2 authenticator (if enabled).
func (c *CompositeAuthenticator) SetHTTPClient(client *http.Client) {
	if c != nil && c.oauth2 != nil {
		c.oauth2.SetHTTPClient(client)
	}
}

// Authenticate validates a Bearer token against static tokens first (zero I/O, constant-time),
// then falls back to OAuth 2.1 verification if configured.
func (c *CompositeAuthenticator) Authenticate(ctx context.Context, token string) (*Principal, error) {
	if token == "" {
		return nil, ErrMissingToken
	}

	if c.staticTokens != nil {
		if p, err := c.staticTokens.Authenticate(ctx, token); err == nil {
			return p, nil
		}
	}

	if c.oauth2 != nil {
		return c.oauth2.Authenticate(ctx, token)
	}

	return nil, ErrInvalidToken
}

// PropagateHTTPContext copies the authenticated Principal from an HTTP request
// context into an MCP handler context (for use with mark3labs/mcp-go
// WithHTTPContextFunc and WithSSEContextFunc).
func PropagateHTTPContext(ctx context.Context, r *http.Request) context.Context {
	if p, ok := PrincipalFromContext(r.Context()); ok {
		ctx = WithPrincipal(ctx, p)
	}
	return ctx
}

// Middleware wraps an HTTP handler with Bearer token authentication and RFC 6750 / RFC 9728
// WWW-Authenticate challenge headers.
func Middleware(authenticator *CompositeAuthenticator, endpointPath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if authenticator == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, err := extractBearerToken(r)
			if err != nil {
				writeAuthError(w, r, authenticator, endpointPath, http.StatusUnauthorized, "", "missing or malformed Authorization Bearer header", nil)
				return
			}

			principal, err := authenticator.Authenticate(r.Context(), token)
			if err != nil {
				var scopeErr *InsufficientScopeError
				if errors.As(err, &scopeErr) {
					writeAuthError(w, r, authenticator, endpointPath, http.StatusForbidden, "insufficient_scope", scopeErr.Error(), scopeErr.RequiredScopes)
					return
				}
				writeAuthError(w, r, authenticator, endpointPath, http.StatusUnauthorized, "invalid_token", "invalid or expired bearer token", nil)
				return
			}

			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	}
}

// extractBearerToken parses "Authorization: Bearer <token>" per RFC 6750 / RFC 9110.
func extractBearerToken(r *http.Request) (string, error) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return "", ErrMissingToken
	}

	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", ErrMissingToken
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ErrMissingToken
	}
	return token, nil
}

func writeAuthError(
	w http.ResponseWriter,
	r *http.Request,
	authenticator *CompositeAuthenticator,
	endpointPath string,
	status int,
	oauthErr string,
	description string,
	requiredScopes []string,
) {
	var params []string

	if authenticator != nil && authenticator.OAuth2Enabled() {
		metaURL := MetadataURL(authenticator.OAuth2Config(), r, endpointPath)
		params = append(params, fmt.Sprintf(`resource_metadata="%s"`, escapeQuotedString(metaURL)))
		if len(requiredScopes) == 0 && len(authenticator.OAuth2Config().RequiredScopes) > 0 && status == http.StatusUnauthorized {
			requiredScopes = authenticator.OAuth2Config().RequiredScopes
		}
	} else {
		realm := DefaultRealm
		if authenticator != nil {
			realm = authenticator.Realm()
		}
		params = append(params, fmt.Sprintf(`realm="%s"`, escapeQuotedString(realm)))
	}

	if oauthErr != "" {
		params = append(params, fmt.Sprintf(`error="%s"`, escapeQuotedString(oauthErr)))
	}
	if description != "" && oauthErr != "" {
		params = append(params, fmt.Sprintf(`error_description="%s"`, escapeQuotedString(description)))
	}
	if len(requiredScopes) > 0 {
		params = append(params, fmt.Sprintf(`scope="%s"`, escapeQuotedString(strings.Join(requiredScopes, " "))))
	}

	w.Header().Set("WWW-Authenticate", "Bearer "+strings.Join(params, ", "))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	code := oauthErr
	if code == "" {
		code = "unauthorized"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": description,
	})
}

func escapeQuotedString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
