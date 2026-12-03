package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDefaultConfigIsValid locks the shipped defaults against Validate —
// a fresh install must never fail startup validation.
func TestDefaultConfigIsValid(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatalf("default config failed validation: %v", err)
	}
}

// mutate applies fn to a copy of the default config.
func mutate(t *testing.T, fn func(*Config)) *Config {
	t.Helper()
	cfg := DefaultConfig()
	fn(cfg)
	return cfg
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Config)
		wantSubstr string // substring expected in the error message
	}{
		{
			name:       "pgvector without database_url",
			mutate:     func(c *Config) { c.Storage.Backend = "pgvector" },
			wantSubstr: `storage.database_url is required when storage.backend is "pgvector"`,
		},
		{
			name:       "unsupported backend",
			mutate:     func(c *Config) { c.Storage.Backend = "mysql" },
			wantSubstr: `storage.backend "mysql" is not supported`,
		},
		{
			name:       "empty backend",
			mutate:     func(c *Config) { c.Storage.Backend = "" },
			wantSubstr: "storage.backend is required",
		},
		{
			name:       "negative dimensions",
			mutate:     func(c *Config) { c.Embedding.Dimensions = -1536 },
			wantSubstr: "embedding.dimensions must be > 0 (got -1536)",
		},
		{
			name:       "zero dimensions",
			mutate:     func(c *Config) { c.Embedding.Dimensions = 0 },
			wantSubstr: "embedding.dimensions must be > 0",
		},
		{
			name:       "negative batch size",
			mutate:     func(c *Config) { c.Embedding.BatchSize = -1 },
			wantSubstr: "embedding.batch_size must be >= 0",
		},
		{
			name:       "negative embedding timeout",
			mutate:     func(c *Config) { c.Embedding.Timeout = -time.Second },
			wantSubstr: "embedding.timeout must be >= 0",
		},
		{
			name:       "unsupported chunk strategy",
			mutate:     func(c *Config) { c.Knowledge.DefaultChunkStrategy = "shred" },
			wantSubstr: `knowledge.default_chunk_strategy "shred" is not supported`,
		},
		{
			name:       "zero chunk max tokens",
			mutate:     func(c *Config) { c.Knowledge.DefaultChunkMaxTokens = 0 },
			wantSubstr: "knowledge.default_chunk_max_tokens must be > 0",
		},
		{
			name:       "zero ttl cleanup interval would panic ticker",
			mutate:     func(c *Config) { c.Context.TTLCleanupInterval = 0 },
			wantSubstr: "context.ttl_cleanup_interval must be > 0",
		},
		{
			name:       "negative gc interval would panic ticker",
			mutate:     func(c *Config) { c.Retention.GCInterval = -time.Hour },
			wantSubstr: "retention.gc_interval must be > 0",
		},
		{
			name:       "unsupported extraction mode",
			mutate:     func(c *Config) { c.Entity.ExtractionMode = "sometimes" },
			wantSubstr: `entity.extraction_mode "sometimes" is not supported`,
		},
		{
			name: "whitelist mode without keywords",
			mutate: func(c *Config) {
				c.Entity.ExtractionMode = "whitelist"
				c.Entity.WhitelistKeywords = nil
			},
			wantSubstr: `entity.whitelist_keywords must not be empty when entity.extraction_mode is "whitelist"`,
		},
		{
			name:       "sample rate above one",
			mutate:     func(c *Config) { c.Entity.SampleRate = 1.5 },
			wantSubstr: "entity.sample_rate must be within [0, 1] (got 1.5)",
		},
		{
			name:       "min confidence below zero",
			mutate:     func(c *Config) { c.Entity.MinConfidence = -0.1 },
			wantSubstr: "entity.min_confidence must be within [0, 1]",
		},
		{
			name:       "unsupported backoff",
			mutate:     func(c *Config) { c.Entity.ExtractionBackoff = "linear" },
			wantSubstr: `entity.extraction_backoff "linear" is not supported`,
		},
		{
			name:       "unsupported dead letter policy",
			mutate:     func(c *Config) { c.Entity.ExtractionDeadLetterPolicy = "explode" },
			wantSubstr: `entity.extraction_dead_letter_policy "explode" is not supported`,
		},
		{
			name: "empty entry in allowed_namespaces",
			mutate: func(c *Config) {
				c.Namespace.AllowedNamespaces = []string{"ns-a", ""}
			},
			wantSubstr: "namespace.allowed_namespaces[1] must not be empty or whitespace",
		},
		{
			name: "whitespace entry in allowed_namespaces",
			mutate: func(c *Config) {
				c.Namespace.AllowedNamespaces = []string{"   "}
			},
			wantSubstr: "namespace.allowed_namespaces[0] must not be empty or whitespace",
		},
		{
			name:       "negative retention days",
			mutate:     func(c *Config) { c.Retention.ConversationRetentionDays = -7 },
			wantSubstr: "retention.conversation_retention_days must be >= 0",
		},
		{
			name:       "unsupported log level",
			mutate:     func(c *Config) { c.Server.LogLevel = "verbose" },
			wantSubstr: `server.log_level "verbose" is not supported`,
		},
		{
			name:       "metrics port out of range",
			mutate:     func(c *Config) { c.Server.MetricsPort = 99999 },
			wantSubstr: "server.metrics_port must be within [1, 65535]",
		},
		{
			name:       "metrics port ignored when metrics disabled",
			mutate:     func(c *Config) { c.Server.MetricsEnabled = false; c.Server.MetricsPort = 0 },
			wantSubstr: "", // valid: port unchecked when metrics are off
		},
		{
			name:       "negative shutdown timeout",
			mutate:     func(c *Config) { c.Server.ShutdownTimeout = -time.Second },
			wantSubstr: "server.shutdown_timeout must be >= 0",
		},
		{
			name:       "negative voice transcript retention days",
			mutate:     func(c *Config) { c.Voice.TranscriptRetentionDays = -1 },
			wantSubstr: "voice.transcript_retention_days must be >= 0",
		},
		{
			name:       "valid voice opt-in and retention",
			mutate:     func(c *Config) { c.Voice.TranscriptStorageEnabled = true; c.Voice.TranscriptRetentionDays = 30 },
			wantSubstr: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mutate(t, tc.mutate).Validate()
			if tc.wantSubstr == "" {
				if err != nil {
					t.Fatalf("expected valid, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected validation error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("expected error containing %q, got:\n%v", tc.wantSubstr, err)
			}
		})
	}
}

// TestValidateReportsAllProblems verifies multiple violations are all
// listed, not just the first.
func TestValidateReportsAllProblems(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Embedding.Dimensions = -1
	cfg.Storage.Backend = "pgvector"
	cfg.Server.LogLevel = "loud"

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{
		"storage.database_url",
		"embedding.dimensions",
		`server.log_level "loud"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected %q in error, got:\n%v", want, err)
		}
	}
	if !strings.HasPrefix(err.Error(), "invalid config:") {
		t.Errorf("expected 'invalid config:' prefix, got: %v", err)
	}
}

// TestLoadRejectsInvalidConfigFile verifies a bad config file fails Load at
// startup with the actionable message.
func TestLoadRejectsInvalidConfigFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  backend: pgvector
embedding:
  dimensions: -5
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected Load to reject invalid config")
	}
	for _, want := range []string{"storage.database_url", "embedding.dimensions"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected %q in error, got: %v", want, err)
		}
	}
}

// TestLoadAcceptsValidOverrides verifies legit overrides still load.
func TestLoadAcceptsValidOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  backend: pgvector
  database_url: postgres://localhost/cortex
embedding:
  dimensions: 768
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Embedding.Dimensions != 768 {
		t.Errorf("expected dimensions override 768, got %d", cfg.Embedding.Dimensions)
	}
	if cfg.Storage.Backend != "pgvector" {
		t.Errorf("expected pgvector backend, got %s", cfg.Storage.Backend)
	}
}

// TestChatTimeoutDefaults verifies both chat-path timeouts default to an
// explicit 120s — matching what the SDK would otherwise apply implicitly,
// so behavior is unchanged but now visible and configurable.
func TestChatTimeoutDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Summarization.Timeout != 120*time.Second {
		t.Errorf("expected summarization.timeout default 120s, got %s", cfg.Summarization.Timeout)
	}
	if cfg.Entity.ExtractionTimeout != 120*time.Second {
		t.Errorf("expected entity.extraction_timeout default 120s, got %s", cfg.Entity.ExtractionTimeout)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

// TestValidateChatTimeouts rejects negative timeouts on both paths.
func TestValidateChatTimeouts(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Config)
		wantSubstr string
	}{
		{
			name:       "negative summarization timeout",
			mutate:     func(c *Config) { c.Summarization.Timeout = -time.Second },
			wantSubstr: "summarization.timeout must be >= 0",
		},
		{
			name:       "negative extraction timeout",
			mutate:     func(c *Config) { c.Entity.ExtractionTimeout = -time.Second },
			wantSubstr: "entity.extraction_timeout must be >= 0",
		},
		{
			name: "zero disables and is valid",
			mutate: func(c *Config) {
				c.Summarization.Timeout = 0
				c.Entity.ExtractionTimeout = 0
			},
			wantSubstr: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mutate(t, tc.mutate).Validate()
			if tc.wantSubstr == "" {
				if err != nil {
					t.Fatalf("expected valid, got: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantSubstr, err)
			}
		})
	}
}

// TestLoadChatTimeoutOverrides verifies the knobs load from a config file.
func TestLoadChatTimeoutOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
summarization:
  timeout: 45s
entity:
  extraction_timeout: 0
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Summarization.Timeout != 45*time.Second {
		t.Errorf("expected summarization.timeout 45s, got %s", cfg.Summarization.Timeout)
	}
	if cfg.Entity.ExtractionTimeout != 0 {
		t.Errorf("expected entity.extraction_timeout 0 (disabled), got %s", cfg.Entity.ExtractionTimeout)
	}
}

// TestValidatePoolSizing covers the pgvector pool sizing knobs: 0 means
// unset (URL params or defaults apply), negatives and inverted ranges are
// rejected.
func TestValidatePoolSizing(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Config)
		wantSubstr string
	}{
		{
			name: "zeros are unset and valid",
			mutate: func(c *Config) {
				c.Storage.PoolMaxConns = 0
				c.Storage.PoolMinConns = 0
			},
		},
		{
			name: "valid explicit values",
			mutate: func(c *Config) {
				c.Storage.PoolMaxConns = 10
				c.Storage.PoolMinConns = 2
			},
		},
		{
			name: "equal min and max valid",
			mutate: func(c *Config) {
				c.Storage.PoolMaxConns = 10
				c.Storage.PoolMinConns = 10
			},
		},
		{
			name:       "negative max conns",
			mutate:     func(c *Config) { c.Storage.PoolMaxConns = -1 },
			wantSubstr: "storage.pool_max_conns must be >= 0",
		},
		{
			name:       "negative min conns",
			mutate:     func(c *Config) { c.Storage.PoolMinConns = -3 },
			wantSubstr: "storage.pool_min_conns must be >= 0",
		},
		{
			name: "min exceeds max",
			mutate: func(c *Config) {
				c.Storage.PoolMaxConns = 5
				c.Storage.PoolMinConns = 9
			},
			wantSubstr: "storage.pool_min_conns (9) must not exceed storage.pool_max_conns (5)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mutate(t, tc.mutate).Validate()
			if tc.wantSubstr == "" {
				if err != nil {
					t.Fatalf("expected valid, got: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantSubstr, err)
			}
		})
	}
}

// TestLoadPoolSizingOverrides verifies the pool knobs load from YAML.
func TestLoadPoolSizingOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  backend: pgvector
  database_url: postgres://localhost/cortex
  pool_max_conns: 40
  pool_min_conns: 10
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Storage.PoolMaxConns != 40 || cfg.Storage.PoolMinConns != 10 {
		t.Errorf("expected 40/10, got %d/%d", cfg.Storage.PoolMaxConns, cfg.Storage.PoolMinConns)
	}
}

func TestLoadNamespaceAndServerHostConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
namespace:
  allowed_namespaces:
    - ns-a
    - ns-b
server:
  host: 127.0.0.1
  metrics_host: 127.0.0.1
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Namespace.AllowedNamespaces) != 2 || cfg.Namespace.AllowedNamespaces[0] != "ns-a" || cfg.Namespace.AllowedNamespaces[1] != "ns-b" {
		t.Errorf("unexpected allowed_namespaces: %v", cfg.Namespace.AllowedNamespaces)
	}
	if cfg.Server.Host != "127.0.0.1" {
		t.Errorf("expected server.host 127.0.0.1, got %q", cfg.Server.Host)
	}
	if cfg.Server.MetricsHost != "127.0.0.1" {
		t.Errorf("expected server.metrics_host 127.0.0.1, got %q", cfg.Server.MetricsHost)
	}
}

func TestValidateRemoteAndAuth(t *testing.T) {
	validSHA256 := strings.Repeat("a", 64)

	cases := []struct {
		name       string
		mutate     func(*Config)
		wantSubstr string
	}{
		{
			name: "valid streamable http with oauth2 and tokens",
			mutate: func(c *Config) {
				c.Server.Transport = "http"
				c.Server.Host = "0.0.0.0"
				c.Server.Port = 9810
				c.Server.HTTPEndpoint = "/mcp"
				c.Auth.Enabled = true
				c.Auth.OAuth2.Enabled = true
				c.Auth.OAuth2.Issuer = "https://idp.example.com"
				c.Auth.OAuth2.ResourceURL = "https://cortex.example.com/mcp"
				c.Auth.OAuth2.AllowedAlgorithms = []string{"RS256", "ES256", "EdDSA"}
				c.Auth.OAuth2.NamespaceClaim = "cortex_namespaces"
				c.Auth.OAuth2.RequireNamespaceScope = true
				c.Auth.Tokens.Enabled = true
				c.Auth.Tokens.Entries = []StaticTokenEntry{
					{Name: "bot", TokenSHA256: validSHA256, Namespaces: []string{"prod"}},
				}
			},
		},
		{
			name:       "unsupported transport",
			mutate:     func(c *Config) { c.Server.Transport = "grpc" },
			wantSubstr: `server.transport "grpc" is not supported`,
		},
		{
			name:       "invalid server port",
			mutate:     func(c *Config) { c.Server.Port = 70000 },
			wantSubstr: "server.port must be within [1, 65535]",
		},
		{
			name:       "http_endpoint without leading slash",
			mutate:     func(c *Config) { c.Server.HTTPEndpoint = "mcp" },
			wantSubstr: "server.http_endpoint must start with '/'",
		},
		{
			name:       "tls cert without key",
			mutate:     func(c *Config) { c.Server.TLSCertFile = "/tmp/cert.pem" },
			wantSubstr: "server.tls_cert_file and server.tls_key_file must both be set",
		},
		{
			name:       "auth enabled with neither oauth2 nor tokens",
			mutate:     func(c *Config) { c.Auth.Enabled = true },
			wantSubstr: "auth.enabled is true, but neither auth.oauth2.enabled nor auth.tokens.enabled is enabled",
		},
		{
			name:       "oauth2 enabled without issuer jwks or introspection",
			mutate:     func(c *Config) { c.Auth.OAuth2.Enabled = true },
			wantSubstr: "auth.oauth2 requires at least one of auth.oauth2.issuer, auth.oauth2.jwks_url, or auth.oauth2.introspection.enabled",
		},
		{
			name: "oauth2 invalid issuer url",
			mutate: func(c *Config) {
				c.Auth.OAuth2.Enabled = true
				c.Auth.OAuth2.Issuer = "not-a-url"
			},
			wantSubstr: "auth.oauth2.issuer",
		},
		{
			name: "oauth2 rejects HS256 algorithm",
			mutate: func(c *Config) {
				c.Auth.OAuth2.Enabled = true
				c.Auth.OAuth2.Issuer = "https://idp.example.com"
				c.Auth.OAuth2.AllowedAlgorithms = []string{"HS256"}
			},
			wantSubstr: `unsupported algorithm "HS256"`,
		},
		{
			name: "oauth2 rejects alg none",
			mutate: func(c *Config) {
				c.Auth.OAuth2.Enabled = true
				c.Auth.OAuth2.Issuer = "https://idp.example.com"
				c.Auth.OAuth2.AllowedAlgorithms = []string{"none"}
			},
			wantSubstr: `unsupported algorithm "none"`,
		},
		{
			name: "oauth2 require_namespace_scope without claim or prefix",
			mutate: func(c *Config) {
				c.Auth.OAuth2.Enabled = true
				c.Auth.OAuth2.Issuer = "https://idp.example.com"
				c.Auth.OAuth2.RequireNamespaceScope = true
			},
			wantSubstr: "auth.oauth2.require_namespace_scope requires auth.oauth2.namespace_claim or auth.oauth2.namespace_scope_prefix",
		},
		{
			name: "oauth2 introspection enabled without endpoint",
			mutate: func(c *Config) {
				c.Auth.OAuth2.Enabled = true
				c.Auth.OAuth2.Introspection.Enabled = true
			},
			wantSubstr: "auth.oauth2.introspection.endpoint is required",
		},
		{
			name: "static tokens enabled without env_var or entries",
			mutate: func(c *Config) {
				c.Auth.Tokens.Enabled = true
				c.Auth.Tokens.EnvVar = ""
			},
			wantSubstr: "auth.tokens.enabled requires auth.tokens.env_var or at least one entry",
		},
		{
			name: "static token entry with neither env nor sha256",
			mutate: func(c *Config) {
				c.Auth.Tokens.Enabled = true
				c.Auth.Tokens.Entries = []StaticTokenEntry{{Name: "empty"}}
			},
			wantSubstr: "auth.tokens.entries[0] must set either token_env or token_sha256",
		},
		{
			name: "static token entry with both env and sha256",
			mutate: func(c *Config) {
				c.Auth.Tokens.Enabled = true
				c.Auth.Tokens.Entries = []StaticTokenEntry{{Name: "both", TokenEnv: "TOK", TokenSHA256: validSHA256}}
			},
			wantSubstr: "auth.tokens.entries[0] must not set both token_env and token_sha256",
		},
		{
			name: "static token entry with malformed sha256",
			mutate: func(c *Config) {
				c.Auth.Tokens.Enabled = true
				c.Auth.Tokens.Entries = []StaticTokenEntry{{Name: "bad", TokenSHA256: "not-hex"}}
			},
			wantSubstr: "auth.tokens.entries[0].token_sha256 must be a 64-character hex-encoded SHA-256 digest",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mutate(t, tc.mutate).Validate()
			if tc.wantSubstr == "" {
				if err != nil {
					t.Fatalf("expected valid, got: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantSubstr, err)
			}
		})
	}
}

func TestLoadRemoteAndAuthYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
server:
  transport: http
  host: 0.0.0.0
  port: 9900
  http_endpoint: /v1/mcp
  stateless: true
  allowed_origins:
    - https://app.example.com

auth:
  enabled: true
  oauth2:
    enabled: true
    resource_url: https://cortex.example.com/v1/mcp
    issuer: https://idp.example.com
    required_scopes:
      - cortex:read
    namespace_claim: cortex_namespaces
    namespace_scope_prefix: "cortex:ns:"
    jwks_cache_ttl: 10m
    clock_skew: 15s
    introspection:
      enabled: true
      endpoint: https://idp.example.com/oauth2/introspect
      cache_ttl: 30s
  tokens:
    enabled: true
    env_var: CUSTOM_CORTEX_TOKEN
    entries:
      - name: ci-runner
        token_env: CI_CORTEX_TOKEN
        namespaces:
          - ci
          - staging
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Server.Transport != "http" || cfg.Server.Host != "0.0.0.0" || cfg.Server.Port != 9900 || cfg.Server.HTTPEndpoint != "/v1/mcp" || !cfg.Server.Stateless {
		t.Errorf("unexpected server config: %+v", cfg.Server)
	}
	if !cfg.Auth.OAuth2.Enabled || cfg.Auth.OAuth2.Issuer != "https://idp.example.com" || cfg.Auth.OAuth2.JWKSCacheTTL != 10*time.Minute {
		t.Errorf("unexpected oauth2 config: %+v", cfg.Auth.OAuth2)
	}
	if !cfg.Auth.OAuth2.Introspection.Enabled || cfg.Auth.OAuth2.Introspection.CacheTTL != 30*time.Second {
		t.Errorf("unexpected introspection config: %+v", cfg.Auth.OAuth2.Introspection)
	}
	if !cfg.Auth.Tokens.Enabled || cfg.Auth.Tokens.EnvVar != "CUSTOM_CORTEX_TOKEN" || len(cfg.Auth.Tokens.Entries) != 1 {
		t.Errorf("unexpected tokens config: %+v", cfg.Auth.Tokens)
	}
}
