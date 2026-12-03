package config

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/petal-labs/cortex/v2/internal/llm"
)

// supportedOAuth2Algorithms lists the asymmetric JWS algorithms accepted for
// OAuth2 JWT verification. "none" and symmetric HS* algorithms are intentionally
// excluded to prevent algorithm-confusion attacks against JWKS keys.
var supportedOAuth2Algorithms = map[string]bool{
	"RS256": true, "RS384": true, "RS512": true,
	"PS256": true, "PS384": true, "PS512": true,
	"ES256": true, "ES384": true, "ES512": true,
	"EdDSA": true,
}

func validateHTTPURL(key, raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Sprintf("%s %q must be a valid http:// or https:// URL", key, raw)
	}
	return ""
}

// validateProvider checks one provider setting: that it is set, that it
// names a known provider, and that the provider supports the feature the
// setting is used for. Returns the problems found, so callers append to the
// aggregated report rather than returning early.
//
// Without this, an unusable pairing passed Validate and failed later at
// client construction — "provider gemini does not support embeddings"
// surfaced on the first search instead of at startup with the other config
// errors.
func validateProvider(key, value string, supports func(llm.Capabilities) bool, feature string, alternatives []string) []string {
	if strings.TrimSpace(value) == "" {
		return []string{fmt.Sprintf("%s is required (supported: %s)",
			key, strings.Join(alternatives, ", "))}
	}

	caps, known := llm.ProviderCapabilities(value)
	if !known {
		return []string{fmt.Sprintf("%s %q is not supported (supported: %s)",
			key, value, strings.Join(llm.SupportedProviders(), ", "))}
	}

	if !supports(caps) {
		return []string{fmt.Sprintf("%s %q does not support %s (supported: %s)",
			key, value, feature, strings.Join(alternatives, ", "))}
	}

	return nil
}

// Validate checks required fields and value ranges, returning an error that
// lists every violation with its config key and an actionable message. It
// is invoked after loading so bad values fail at startup with a clear
// message instead of late and opaquely (e.g. a time.NewTicker panic on a
// non-positive interval, or a pgvector backend without database_url).
func (c *Config) Validate() error {
	var problems []string

	// Storage
	switch c.Storage.Backend {
	case "sqlite":
	case "pgvector":
		if strings.TrimSpace(c.Storage.DatabaseURL) == "" {
			problems = append(problems,
				`storage.database_url is required when storage.backend is "pgvector"`)
		}
	case "":
		problems = append(problems,
			`storage.backend is required (supported: "sqlite", "pgvector")`)
	default:
		problems = append(problems, fmt.Sprintf(
			`storage.backend %q is not supported (supported: "sqlite", "pgvector")`, c.Storage.Backend))
	}
	if c.Storage.PoolMaxConns < 0 {
		problems = append(problems, fmt.Sprintf(
			"storage.pool_max_conns must be >= 0, 0 uses the database URL params or the default (got %d)",
			c.Storage.PoolMaxConns))
	}
	if c.Storage.PoolMinConns < 0 {
		problems = append(problems, fmt.Sprintf(
			"storage.pool_min_conns must be >= 0, 0 uses the database URL params or the default (got %d)",
			c.Storage.PoolMinConns))
	}
	if c.Storage.PoolMaxConns > 0 && c.Storage.PoolMinConns > 0 && c.Storage.PoolMinConns > c.Storage.PoolMaxConns {
		problems = append(problems, fmt.Sprintf(
			"storage.pool_min_conns (%d) must not exceed storage.pool_max_conns (%d)",
			c.Storage.PoolMinConns, c.Storage.PoolMaxConns))
	}

	// Embedding
	problems = append(problems, validateProvider(
		"embedding.provider", c.Embedding.Provider,
		func(caps llm.Capabilities) bool { return caps.Embeddings },
		"embeddings", llm.EmbeddingProviders())...)

	if c.Embedding.Dimensions <= 0 {
		problems = append(problems, fmt.Sprintf(
			"embedding.dimensions must be > 0 (got %d)", c.Embedding.Dimensions))
	}
	if c.Embedding.BatchSize < 0 {
		problems = append(problems, fmt.Sprintf(
			"embedding.batch_size must be >= 0, 0 means no limit (got %d)", c.Embedding.BatchSize))
	}
	if c.Embedding.CacheSize < 0 {
		problems = append(problems, fmt.Sprintf(
			"embedding.cache_size must be >= 0 (got %d)", c.Embedding.CacheSize))
	}
	if c.Embedding.Timeout < 0 {
		problems = append(problems, fmt.Sprintf(
			"embedding.timeout must be >= 0, 0 disables the timeout (got %s)", c.Embedding.Timeout))
	}

	// Summarization. Entity extraction reuses this provider with
	// entity.extraction_model, so a provider without chat breaks both.
	problems = append(problems, validateProvider(
		"summarization.provider", c.Summarization.Provider,
		func(caps llm.Capabilities) bool { return caps.Chat },
		"summarization", llm.ChatProviders())...)

	if c.Summarization.MaxTokens < 0 {
		problems = append(problems, fmt.Sprintf(
			"summarization.max_tokens must be >= 0 (got %d)", c.Summarization.MaxTokens))
	}
	if c.Summarization.Timeout < 0 {
		problems = append(problems, fmt.Sprintf(
			"summarization.timeout must be >= 0, 0 disables the timeout (got %s)", c.Summarization.Timeout))
	}

	// Conversation
	if c.Conversation.AutoSummarizeThreshold < 0 {
		problems = append(problems, fmt.Sprintf(
			"conversation.auto_summarize_threshold must be >= 0, 0 disables auto-summarization (got %d)",
			c.Conversation.AutoSummarizeThreshold))
	}
	if c.Conversation.DefaultHistoryLimit < 0 {
		problems = append(problems, fmt.Sprintf(
			"conversation.default_history_limit must be >= 0 (got %d)", c.Conversation.DefaultHistoryLimit))
	}

	// Knowledge
	switch c.Knowledge.DefaultChunkStrategy {
	case "fixed", "sentence", "paragraph", "semantic":
	case "":
		problems = append(problems, "knowledge.default_chunk_strategy is required "+
			`(supported: "fixed", "sentence", "paragraph", "semantic")`)
	default:
		problems = append(problems, fmt.Sprintf(
			`knowledge.default_chunk_strategy %q is not supported (supported: "fixed", "sentence", "paragraph", "semantic")`,
			c.Knowledge.DefaultChunkStrategy))
	}
	if c.Knowledge.DefaultChunkMaxTokens <= 0 {
		problems = append(problems, fmt.Sprintf(
			"knowledge.default_chunk_max_tokens must be > 0 (got %d)", c.Knowledge.DefaultChunkMaxTokens))
	}
	if c.Knowledge.DefaultChunkOverlap < 0 {
		problems = append(problems, fmt.Sprintf(
			"knowledge.default_chunk_overlap must be >= 0 (got %d)", c.Knowledge.DefaultChunkOverlap))
	}
	if c.Knowledge.DefaultSearchTopK <= 0 {
		problems = append(problems, fmt.Sprintf(
			"knowledge.default_search_top_k must be > 0 (got %d)", c.Knowledge.DefaultSearchTopK))
	}

	// Context — time.NewTicker panics on non-positive intervals.
	if c.Context.TTLCleanupInterval <= 0 {
		problems = append(problems, fmt.Sprintf(
			"context.ttl_cleanup_interval must be > 0 (got %s)", c.Context.TTLCleanupInterval))
	}
	if c.Context.HistoryRetentionDays < 0 {
		problems = append(problems, fmt.Sprintf(
			"context.history_retention_days must be >= 0, 0 retains forever (got %d)", c.Context.HistoryRetentionDays))
	}

	// Entity
	switch c.Entity.ExtractionMode {
	case "off", "sampled", "whitelist", "full":
	default:
		problems = append(problems, fmt.Sprintf(
			`entity.extraction_mode %q is not supported (supported: "off", "sampled", "whitelist", "full")`,
			c.Entity.ExtractionMode))
	}
	if c.Entity.ExtractionMode == "whitelist" && len(c.Entity.WhitelistKeywords) == 0 {
		problems = append(problems,
			"entity.whitelist_keywords must not be empty when entity.extraction_mode is \"whitelist\" "+
				"(nothing would ever be extracted)")
	}
	if c.Entity.SampleRate < 0 || c.Entity.SampleRate > 1 {
		problems = append(problems, fmt.Sprintf(
			"entity.sample_rate must be within [0, 1] (got %v)", c.Entity.SampleRate))
	}
	if c.Entity.MinConfidence < 0 || c.Entity.MinConfidence > 1 {
		problems = append(problems, fmt.Sprintf(
			"entity.min_confidence must be within [0, 1] (got %v)", c.Entity.MinConfidence))
	}
	if c.Entity.AliasFuzzyThreshold < 0 || c.Entity.AliasFuzzyThreshold > 1 {
		problems = append(problems, fmt.Sprintf(
			"entity.alias_fuzzy_threshold must be within [0, 1] (got %v)", c.Entity.AliasFuzzyThreshold))
	}
	if c.Entity.ExtractionBatchSize < 0 {
		problems = append(problems, fmt.Sprintf(
			"entity.extraction_batch_size must be >= 0 (got %d)", c.Entity.ExtractionBatchSize))
	}
	if c.Entity.ExtractionInterval < 0 {
		problems = append(problems, fmt.Sprintf(
			"entity.extraction_interval must be >= 0 (got %s)", c.Entity.ExtractionInterval))
	}
	if c.Entity.ExtractionMaxAttempts < 0 {
		problems = append(problems, fmt.Sprintf(
			"entity.extraction_max_attempts must be >= 0 (got %d)", c.Entity.ExtractionMaxAttempts))
	}
	switch c.Entity.ExtractionBackoff {
	case "fixed", "exponential":
	default:
		problems = append(problems, fmt.Sprintf(
			`entity.extraction_backoff %q is not supported (supported: "fixed", "exponential")`,
			c.Entity.ExtractionBackoff))
	}
	switch c.Entity.ExtractionDeadLetterPolicy {
	case "retain", "drop":
	default:
		problems = append(problems, fmt.Sprintf(
			`entity.extraction_dead_letter_policy %q is not supported (supported: "retain", "drop")`,
			c.Entity.ExtractionDeadLetterPolicy))
	}
	if c.Entity.ExtractionTimeout < 0 {
		problems = append(problems, fmt.Sprintf(
			"entity.extraction_timeout must be >= 0, 0 disables the timeout (got %s)", c.Entity.ExtractionTimeout))
	}

	// Retention — time.NewTicker panics on non-positive intervals.
	if c.Retention.ConversationRetentionDays < 0 {
		problems = append(problems, fmt.Sprintf(
			"retention.conversation_retention_days must be >= 0, 0 disables auto-delete (got %d)",
			c.Retention.ConversationRetentionDays))
	}
	if c.Retention.EntityStaleDays < 0 {
		problems = append(problems, fmt.Sprintf(
			"retention.entity_stale_days must be >= 0, 0 disables pruning (got %d)",
			c.Retention.EntityStaleDays))
	}
	if c.Retention.ContextRunRetentionDays < 0 {
		problems = append(problems, fmt.Sprintf(
			"retention.context_run_retention_days must be >= 0 (got %d)",
			c.Retention.ContextRunRetentionDays))
	}
	if c.Retention.GCInterval <= 0 {
		problems = append(problems, fmt.Sprintf(
			"retention.gc_interval must be > 0 (got %s)", c.Retention.GCInterval))
	}

	// Voice
	if c.Voice.TranscriptRetentionDays < 0 {
		problems = append(problems, fmt.Sprintf(
			"voice.transcript_retention_days must be >= 0, 0 disables voice-specific auto-delete (got %d)",
			c.Voice.TranscriptRetentionDays))
	}

	// Namespace
	for i, ns := range c.Namespace.AllowedNamespaces {
		if strings.TrimSpace(ns) == "" {
			problems = append(problems, fmt.Sprintf(
				"namespace.allowed_namespaces[%d] must not be empty or whitespace", i))
		}
	}

	// Server
	switch c.Server.Transport {
	case "", "stdio", "http", "streamable-http", "sse":
	default:
		problems = append(problems, fmt.Sprintf(
			`server.transport %q is not supported (supported: "stdio", "http", "streamable-http", "sse")`,
			c.Server.Transport))
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		problems = append(problems, fmt.Sprintf(
			"server.port must be within [1, 65535] (got %d)", c.Server.Port))
	}
	if c.Server.HTTPEndpoint != "" && !strings.HasPrefix(c.Server.HTTPEndpoint, "/") {
		problems = append(problems, fmt.Sprintf(
			"server.http_endpoint must start with '/' (got %q)", c.Server.HTTPEndpoint))
	}
	if (strings.TrimSpace(c.Server.TLSCertFile) == "") != (strings.TrimSpace(c.Server.TLSKeyFile) == "") {
		problems = append(problems,
			"server.tls_cert_file and server.tls_key_file must both be set when enabling TLS")
	}
	switch c.Server.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		problems = append(problems, fmt.Sprintf(
			`server.log_level %q is not supported (supported: "debug", "info", "warn", "error")`,
			c.Server.LogLevel))
	}
	if c.Server.MetricsEnabled && (c.Server.MetricsPort < 1 || c.Server.MetricsPort > 65535) {
		problems = append(problems, fmt.Sprintf(
			"server.metrics_port must be within [1, 65535] when metrics are enabled (got %d)",
			c.Server.MetricsPort))
	}
	if c.Server.ShutdownTimeout < 0 {
		problems = append(problems, fmt.Sprintf(
			"server.shutdown_timeout must be >= 0, 0 uses the default %s (got %s)",
			30*time.Second, c.Server.ShutdownTimeout))
	}

	// Auth
	problems = append(problems, validateAuth(&c.Auth)...)

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("invalid config:\n  - %s", strings.Join(problems, "\n  - "))
}

func validateAuth(a *AuthConfig) []string {
	var problems []string

	if a.Enabled && !a.OAuth2.Enabled && !a.Tokens.Enabled {
		problems = append(problems,
			"auth.enabled is true, but neither auth.oauth2.enabled nor auth.tokens.enabled is enabled")
	}

	if a.OAuth2.Enabled {
		o := &a.OAuth2
		if strings.TrimSpace(o.Issuer) == "" && strings.TrimSpace(o.JWKSURL) == "" && !o.Introspection.Enabled {
			problems = append(problems,
				"auth.oauth2 requires at least one of auth.oauth2.issuer, auth.oauth2.jwks_url, or auth.oauth2.introspection.enabled")
		}
		if o.ResourceURL != "" {
			if msg := validateHTTPURL("auth.oauth2.resource_url", o.ResourceURL); msg != "" {
				problems = append(problems, msg)
			}
		}
		if o.Issuer != "" {
			if msg := validateHTTPURL("auth.oauth2.issuer", o.Issuer); msg != "" {
				problems = append(problems, msg)
			}
		}
		if o.JWKSURL != "" {
			if msg := validateHTTPURL("auth.oauth2.jwks_url", o.JWKSURL); msg != "" {
				problems = append(problems, msg)
			}
		}
		for i, as := range o.AuthorizationServers {
			if msg := validateHTTPURL(fmt.Sprintf("auth.oauth2.authorization_servers[%d]", i), as); msg != "" {
				problems = append(problems, msg)
			}
		}
		for _, alg := range o.AllowedAlgorithms {
			if !supportedOAuth2Algorithms[alg] {
				problems = append(problems, fmt.Sprintf(
					"auth.oauth2.allowed_algorithms contains unsupported algorithm %q (supported: RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384, ES512, EdDSA)",
					alg))
			}
		}
		if o.RequireNamespaceScope && strings.TrimSpace(o.NamespaceClaim) == "" && strings.TrimSpace(o.NamespaceScopePrefix) == "" {
			problems = append(problems,
				"auth.oauth2.require_namespace_scope requires auth.oauth2.namespace_claim or auth.oauth2.namespace_scope_prefix")
		}
		if o.JWKSCacheTTL < 0 {
			problems = append(problems, fmt.Sprintf(
				"auth.oauth2.jwks_cache_ttl must be >= 0 (got %s)", o.JWKSCacheTTL))
		}
		if o.ClockSkew < 0 {
			problems = append(problems, fmt.Sprintf(
				"auth.oauth2.clock_skew must be >= 0 (got %s)", o.ClockSkew))
		}
		if o.HTTPTimeout < 0 {
			problems = append(problems, fmt.Sprintf(
				"auth.oauth2.http_timeout must be >= 0 (got %s)", o.HTTPTimeout))
		}
		if o.Introspection.Enabled {
			if strings.TrimSpace(o.Introspection.Endpoint) == "" {
				problems = append(problems,
					"auth.oauth2.introspection.endpoint is required when auth.oauth2.introspection.enabled is true")
			} else if msg := validateHTTPURL("auth.oauth2.introspection.endpoint", o.Introspection.Endpoint); msg != "" {
				problems = append(problems, msg)
			}
			if o.Introspection.CacheTTL < 0 {
				problems = append(problems, fmt.Sprintf(
					"auth.oauth2.introspection.cache_ttl must be >= 0 (got %s)", o.Introspection.CacheTTL))
			}
		}
	}

	if a.Tokens.Enabled {
		if strings.TrimSpace(a.Tokens.EnvVar) == "" && len(a.Tokens.Entries) == 0 {
			problems = append(problems,
				"auth.tokens.enabled requires auth.tokens.env_var or at least one entry in auth.tokens.entries")
		}
		for i, entry := range a.Tokens.Entries {
			hasEnv := strings.TrimSpace(entry.TokenEnv) != ""
			hasHash := strings.TrimSpace(entry.TokenSHA256) != ""
			switch {
			case !hasEnv && !hasHash:
				problems = append(problems, fmt.Sprintf(
					"auth.tokens.entries[%d] must set either token_env or token_sha256", i))
			case hasEnv && hasHash:
				problems = append(problems, fmt.Sprintf(
					"auth.tokens.entries[%d] must not set both token_env and token_sha256", i))
			case hasHash:
				decoded, err := hex.DecodeString(strings.TrimSpace(entry.TokenSHA256))
				if err != nil || len(decoded) != 32 {
					problems = append(problems, fmt.Sprintf(
						"auth.tokens.entries[%d].token_sha256 must be a 64-character hex-encoded SHA-256 digest", i))
				}
			}
		}
	}

	return problems
}
