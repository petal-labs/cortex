// Package mcpauth provides reusable OAuth 2.1 Resource Server (RFC 9728 / MCP
// Authorization specification), static Bearer token authentication, DNS-rebinding
// Host/Origin defense, CORS middleware, and remote Streamable HTTP / SSE server
// wrappers for Go MCP servers.
//
// This package has no dependency on Cortex internal packages and is part of
// Cortex's SemVer-covered public API.
package mcpauth

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultTokenEnvVar is the default environment variable checked for a
	// static Bearer token when StaticTokenConfig.EnvVar is unset.
	DefaultTokenEnvVar = "MCP_AUTH_TOKEN"

	// DefaultRealm is the default WWW-Authenticate realm for non-OAuth2 challenges.
	DefaultRealm = "mcp"

	// DefaultOAuthClientIDEnv is the default environment variable for RFC 7662
	// introspection client_id credentials.
	DefaultOAuthClientIDEnv = "MCP_OAUTH_CLIENT_ID"

	// DefaultOAuthClientSecretEnv is the default environment variable for RFC 7662
	// introspection client_secret credentials.
	DefaultOAuthClientSecretEnv = "MCP_OAUTH_CLIENT_SECRET"
)

// Config configures authentication and authorization for remote MCP HTTP/SSE transports.
type Config struct {
	// Enabled explicitly turns on authentication for HTTP/SSE transports.
	// Authentication is also active whenever OAuth2 or Tokens is enabled, or
	// when the configured static token environment variable is set.
	Enabled bool `mapstructure:"enabled" yaml:"enabled" json:"enabled"`

	// Realm customizes the WWW-Authenticate Bearer realm when OAuth2 is disabled.
	// Defaults to "mcp" if empty.
	Realm string `mapstructure:"realm" yaml:"realm" json:"realm"`

	// OAuth2 configures MCP OAuth 2.1 Resource Server validation (RFC 9728 + JWT/JWKS/Introspection).
	OAuth2 OAuth2Config `mapstructure:"oauth2" yaml:"oauth2" json:"oauth2"`

	// Tokens configures static Bearer token / API key authentication.
	Tokens StaticTokenConfig `mapstructure:"tokens" yaml:"tokens" json:"tokens"`
}

// OAuth2Config configures an MCP OAuth 2.1 Resource Server (RFC 9728 + JWT/JWKS/Introspection).
type OAuth2Config struct {
	Enabled               bool                `mapstructure:"enabled" yaml:"enabled" json:"enabled"`
	ResourceURL           string              `mapstructure:"resource_url" yaml:"resource_url" json:"resource_url,omitempty"`
	Issuer                string              `mapstructure:"issuer" yaml:"issuer" json:"issuer,omitempty"`
	AuthorizationServers  []string            `mapstructure:"authorization_servers" yaml:"authorization_servers" json:"authorization_servers,omitempty"`
	JWKSURL               string              `mapstructure:"jwks_url" yaml:"jwks_url" json:"jwks_url,omitempty"`
	Audience              string              `mapstructure:"audience" yaml:"audience" json:"audience,omitempty"`
	RequiredScopes        []string            `mapstructure:"required_scopes" yaml:"required_scopes" json:"required_scopes,omitempty"`
	ScopesSupported       []string            `mapstructure:"scopes_supported" yaml:"scopes_supported" json:"scopes_supported,omitempty"`
	AllowedAlgorithms     []string            `mapstructure:"allowed_algorithms" yaml:"allowed_algorithms" json:"allowed_algorithms,omitempty"`
	NamespaceClaim        string              `mapstructure:"namespace_claim" yaml:"namespace_claim" json:"namespace_claim,omitempty"`
	NamespaceScopePrefix  string              `mapstructure:"namespace_scope_prefix" yaml:"namespace_scope_prefix" json:"namespace_scope_prefix,omitempty"`
	RequireNamespaceScope bool                `mapstructure:"require_namespace_scope" yaml:"require_namespace_scope" json:"require_namespace_scope,omitempty"`
	JWKSCacheTTL          time.Duration       `mapstructure:"jwks_cache_ttl" yaml:"jwks_cache_ttl" json:"jwks_cache_ttl,omitempty"`
	ClockSkew             time.Duration       `mapstructure:"clock_skew" yaml:"clock_skew" json:"clock_skew,omitempty"`
	HTTPTimeout           time.Duration       `mapstructure:"http_timeout" yaml:"http_timeout" json:"http_timeout,omitempty"`
	Introspection         IntrospectionConfig `mapstructure:"introspection" yaml:"introspection" json:"introspection"`
}

// IntrospectionConfig configures RFC 7662 OAuth 2.0 Token Introspection for opaque tokens.
type IntrospectionConfig struct {
	Enabled         bool          `mapstructure:"enabled" yaml:"enabled" json:"enabled"`
	Endpoint        string        `mapstructure:"endpoint" yaml:"endpoint" json:"endpoint,omitempty"`
	ClientIDEnv     string        `mapstructure:"client_id_env" yaml:"client_id_env" json:"client_id_env,omitempty"`
	ClientSecretEnv string        `mapstructure:"client_secret_env" yaml:"client_secret_env" json:"client_secret_env,omitempty"`
	CacheTTL        time.Duration `mapstructure:"cache_ttl" yaml:"cache_ttl" json:"cache_ttl,omitempty"`
}

// StaticTokenConfig configures static Bearer token / API key authentication.
// Raw secrets are loaded from environment variables (never plaintext in config
// files) or verified against SHA-256 hex digests.
type StaticTokenConfig struct {
	Enabled bool               `mapstructure:"enabled" yaml:"enabled" json:"enabled"`
	EnvVar  string             `mapstructure:"env_var" yaml:"env_var" json:"env_var,omitempty"`
	Entries []StaticTokenEntry `mapstructure:"entries" yaml:"entries" json:"entries,omitempty"`
}

// StaticTokenEntry defines a named static Bearer token with optional namespace scoping.
type StaticTokenEntry struct {
	Name        string   `mapstructure:"name" yaml:"name" json:"name,omitempty"`
	TokenEnv    string   `mapstructure:"token_env" yaml:"token_env" json:"token_env,omitempty"`
	TokenSHA256 string   `mapstructure:"token_sha256" yaml:"token_sha256" json:"token_sha256,omitempty"`
	Namespaces  []string `mapstructure:"namespaces" yaml:"namespaces" json:"namespaces,omitempty"`
}

// DefaultConfig returns a Config populated with safe defaults for standalone MCP servers.
func DefaultConfig() Config {
	return Config{
		Enabled: false,
		Realm:   DefaultRealm,
		OAuth2: OAuth2Config{
			Enabled:      false,
			JWKSCacheTTL: 5 * time.Minute,
			ClockSkew:    30 * time.Second,
			HTTPTimeout:  10 * time.Second,
			Introspection: IntrospectionConfig{
				Enabled:         false,
				ClientIDEnv:     DefaultOAuthClientIDEnv,
				ClientSecretEnv: DefaultOAuthClientSecretEnv,
			},
		},
		Tokens: StaticTokenConfig{
			Enabled: false,
			EnvVar:  DefaultTokenEnvVar,
		},
	}
}

// Validate checks Config fields and returns an aggregated error listing every violation.
func (c *Config) Validate() error {
	problems := c.ValidateProblems("")
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("invalid auth config:\n  - %s", strings.Join(problems, "\n  - "))
}

// ValidateProblems validates Config and returns human-readable error strings using
// the given dotted config key prefix (e.g., "auth" -> "auth.oauth2.issuer").
// An empty prefix omits the leading prefix.
func (c *Config) ValidateProblems(prefix string) []string {
	if c == nil {
		return nil
	}
	key := func(name string) string {
		if prefix == "" {
			return name
		}
		return prefix + "." + name
	}

	var problems []string

	if c.Enabled && !c.OAuth2.Enabled && !c.Tokens.Enabled {
		problems = append(problems, fmt.Sprintf(
			"%s is true, but neither %s nor %s is enabled",
			key("enabled"), key("oauth2.enabled"), key("tokens.enabled")))
	}

	if c.OAuth2.Enabled {
		o := &c.OAuth2
		if strings.TrimSpace(o.Issuer) == "" && strings.TrimSpace(o.JWKSURL) == "" && !o.Introspection.Enabled {
			problems = append(problems, fmt.Sprintf(
				"%s requires at least one of %s, %s, or %s",
				key("oauth2"), key("oauth2.issuer"), key("oauth2.jwks_url"), key("oauth2.introspection.enabled")))
		}
		if o.ResourceURL != "" {
			if msg := validateHTTPURL(key("oauth2.resource_url"), o.ResourceURL); msg != "" {
				problems = append(problems, msg)
			}
		}
		if o.Issuer != "" {
			if msg := validateHTTPURL(key("oauth2.issuer"), o.Issuer); msg != "" {
				problems = append(problems, msg)
			}
		}
		if o.JWKSURL != "" {
			if msg := validateHTTPURL(key("oauth2.jwks_url"), o.JWKSURL); msg != "" {
				problems = append(problems, msg)
			}
		}
		for i, as := range o.AuthorizationServers {
			if msg := validateHTTPURL(fmt.Sprintf("%s[%d]", key("oauth2.authorization_servers"), i), as); msg != "" {
				problems = append(problems, msg)
			}
		}
		for _, alg := range o.AllowedAlgorithms {
			if !isSupportedAsymmetricAlg(alg) {
				problems = append(problems, fmt.Sprintf(
					"%s contains unsupported algorithm %q (supported: RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384, ES512, EdDSA)",
					key("oauth2.allowed_algorithms"), alg))
			}
		}
		if o.RequireNamespaceScope && strings.TrimSpace(o.NamespaceClaim) == "" && strings.TrimSpace(o.NamespaceScopePrefix) == "" {
			problems = append(problems, fmt.Sprintf(
				"%s requires %s or %s",
				key("oauth2.require_namespace_scope"), key("oauth2.namespace_claim"), key("oauth2.namespace_scope_prefix")))
		}
		if o.JWKSCacheTTL < 0 {
			problems = append(problems, fmt.Sprintf(
				"%s must be >= 0 (got %s)", key("oauth2.jwks_cache_ttl"), o.JWKSCacheTTL))
		}
		if o.ClockSkew < 0 {
			problems = append(problems, fmt.Sprintf(
				"%s must be >= 0 (got %s)", key("oauth2.clock_skew"), o.ClockSkew))
		}
		if o.HTTPTimeout < 0 {
			problems = append(problems, fmt.Sprintf(
				"%s must be >= 0 (got %s)", key("oauth2.http_timeout"), o.HTTPTimeout))
		}
		if o.Introspection.Enabled {
			if strings.TrimSpace(o.Introspection.Endpoint) == "" {
				problems = append(problems, fmt.Sprintf(
					"%s is required when %s is true",
					key("oauth2.introspection.endpoint"), key("oauth2.introspection.enabled")))
			} else if msg := validateHTTPURL(key("oauth2.introspection.endpoint"), o.Introspection.Endpoint); msg != "" {
				problems = append(problems, msg)
			}
			if o.Introspection.CacheTTL < 0 {
				problems = append(problems, fmt.Sprintf(
					"%s must be >= 0 (got %s)", key("oauth2.introspection.cache_ttl"), o.Introspection.CacheTTL))
			}
		}
	}

	if c.Tokens.Enabled {
		if strings.TrimSpace(c.Tokens.EnvVar) == "" && len(c.Tokens.Entries) == 0 {
			problems = append(problems, fmt.Sprintf(
				"%s requires %s or at least one entry in %s",
				key("tokens.enabled"), key("tokens.env_var"), key("tokens.entries")))
		}
		for i, entry := range c.Tokens.Entries {
			hasEnv := strings.TrimSpace(entry.TokenEnv) != ""
			hasHash := strings.TrimSpace(entry.TokenSHA256) != ""
			entryKey := fmt.Sprintf("%s[%d]", key("tokens.entries"), i)
			switch {
			case !hasEnv && !hasHash:
				problems = append(problems, fmt.Sprintf(
					"%s must set either token_env or token_sha256", entryKey))
			case hasEnv && hasHash:
				problems = append(problems, fmt.Sprintf(
					"%s must not set both token_env and token_sha256", entryKey))
			case hasHash:
				decoded, err := hex.DecodeString(strings.TrimSpace(entry.TokenSHA256))
				if err != nil || len(decoded) != 32 {
					problems = append(problems, fmt.Sprintf(
						"%s.token_sha256 must be a 64-character hex-encoded SHA-256 digest", entryKey))
				}
			}
		}
	}

	return problems
}

func validateHTTPURL(key, raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Sprintf("%s %q must be a valid http:// or https:// URL", key, raw)
	}
	return ""
}
