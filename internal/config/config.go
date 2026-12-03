package config

import (
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/viper"
)

// Config holds all configuration for Cortex.
type Config struct {
	Storage       StorageConfig       `mapstructure:"storage"`
	Embedding     EmbeddingConfig     `mapstructure:"embedding"`
	Summarization SummarizationConfig `mapstructure:"summarization"`
	Conversation  ConversationConfig  `mapstructure:"conversation"`
	Knowledge     KnowledgeConfig     `mapstructure:"knowledge"`
	Context       ContextConfig       `mapstructure:"context"`
	Entity        EntityConfig        `mapstructure:"entity"`
	Retention     RetentionConfig     `mapstructure:"retention"`
	Voice         VoiceConfig         `mapstructure:"voice"`
	Namespace     NamespaceConfig     `mapstructure:"namespace"`
	Server        ServerConfig        `mapstructure:"server"`
	Auth          AuthConfig          `mapstructure:"auth"`
}

// StorageConfig configures the storage backend.
type StorageConfig struct {
	Backend     string `mapstructure:"backend"`      // "sqlite" or "pgvector"
	DataDir     string `mapstructure:"data_dir"`     // For SQLite
	DatabaseURL string `mapstructure:"database_url"` // For pgvector

	// Pool sizing for pgvector. 0 = unset: the database URL's
	// pool_max_conns/pool_min_conns query params apply, falling back to
	// built-in defaults. Explicit values take precedence over the URL.
	// int32 matches pgxpool's native field type so no conversion is needed.
	PoolMaxConns int32 `mapstructure:"pool_max_conns"`
	PoolMinConns int32 `mapstructure:"pool_min_conns"`
}

// EmbeddingConfig configures embedding generation.
type EmbeddingConfig struct {
	Provider   string        `mapstructure:"provider"`
	Model      string        `mapstructure:"model"`
	Dimensions int           `mapstructure:"dimensions"`
	BatchSize  int           `mapstructure:"batch_size"`
	CacheSize  int           `mapstructure:"cache_size"`
	Timeout    time.Duration `mapstructure:"timeout"`
}

// SummarizationConfig configures LLM summarization.
type SummarizationConfig struct {
	Provider  string        `mapstructure:"provider"`
	Model     string        `mapstructure:"model"`
	MaxTokens int           `mapstructure:"max_tokens"`
	Timeout   time.Duration `mapstructure:"timeout"`
}

// ConversationConfig configures conversation memory.
type ConversationConfig struct {
	AutoSummarizeThreshold int  `mapstructure:"auto_summarize_threshold"`
	DefaultHistoryLimit    int  `mapstructure:"default_history_limit"`
	SemanticSearchEnabled  bool `mapstructure:"semantic_search_enabled"`
}

// KnowledgeConfig configures the knowledge store.
type KnowledgeConfig struct {
	DefaultChunkStrategy  string `mapstructure:"default_chunk_strategy"`
	DefaultChunkMaxTokens int    `mapstructure:"default_chunk_max_tokens"`
	DefaultChunkOverlap   int    `mapstructure:"default_chunk_overlap"`
	DefaultSearchTopK     int    `mapstructure:"default_search_top_k"`
}

// ContextConfig configures workflow context.
type ContextConfig struct {
	TTLCleanupInterval   time.Duration `mapstructure:"ttl_cleanup_interval"`
	HistoryRetentionDays int           `mapstructure:"history_retention_days"`
}

// EntityConfig configures entity memory.
type EntityConfig struct {
	ExtractionMode               string        `mapstructure:"extraction_mode"` // "off", "sampled", "whitelist", "full"
	ExtractionModel              string        `mapstructure:"extraction_model"`
	ExtractionBatchSize          int           `mapstructure:"extraction_batch_size"`
	ExtractionInterval           time.Duration `mapstructure:"extraction_interval"`
	SampleRate                   float64       `mapstructure:"sample_rate"`
	WhitelistKeywords            []string      `mapstructure:"whitelist_keywords"`
	SummaryRegenerationThreshold int           `mapstructure:"summary_regeneration_threshold"`
	MinConfidence                float64       `mapstructure:"min_confidence"`
	MinMentionsToKeep            int           `mapstructure:"min_mentions_to_keep"`
	AliasFuzzyThreshold          float64       `mapstructure:"alias_fuzzy_threshold"`
	ExtractionMaxAttempts        int           `mapstructure:"extraction_max_attempts"`
	ExtractionBackoff            string        `mapstructure:"extraction_backoff"`            // "fixed", "exponential"
	ExtractionDeadLetterPolicy   string        `mapstructure:"extraction_dead_letter_policy"` // "retain", "drop"
	ExtractionTimeout            time.Duration `mapstructure:"extraction_timeout"`
}

// RetentionConfig configures data lifecycle.
type RetentionConfig struct {
	ConversationRetentionDays int           `mapstructure:"conversation_retention_days"`
	EntityStaleDays           int           `mapstructure:"entity_stale_days"`
	ContextRunRetentionDays   int           `mapstructure:"context_run_retention_days"`
	GCInterval                time.Duration `mapstructure:"gc_interval"`
}

// VoiceConfig configures privacy, opt-in persistence, and retention for voice transcripts.
type VoiceConfig struct {
	// TranscriptStorageEnabled controls whether committed voice transcripts may be
	// persisted in conversation memory. Default is false (explicit opt-in).
	TranscriptStorageEnabled bool `mapstructure:"transcript_storage_enabled"`

	// TranscriptRetentionDays controls automatic garbage collection of persisted
	// voice transcripts in days. 0 disables voice-specific auto-deletion.
	TranscriptRetentionDays int `mapstructure:"transcript_retention_days"`
}

// NamespaceConfig configures namespace isolation.
type NamespaceConfig struct {
	AllowedNamespaces []string `mapstructure:"allowed_namespaces"`
}

// ServerConfig configures the server.
type ServerConfig struct {
	Transport         string        `mapstructure:"transport"`       // "stdio", "http", "streamable-http", "sse"
	Host              string        `mapstructure:"host"`            // Bind host for HTTP/SSE (default "127.0.0.1")
	Port              int           `mapstructure:"port"`            // Listen port for HTTP/SSE (default 9810)
	HTTPEndpoint      string        `mapstructure:"http_endpoint"`   // Streamable HTTP path (default "/mcp")
	Stateless         bool          `mapstructure:"stateless"`       // Streamable HTTP stateless mode
	TLSCertFile       string        `mapstructure:"tls_cert_file"`   // Optional TLS certificate file
	TLSKeyFile        string        `mapstructure:"tls_key_file"`    // Optional TLS private key file
	AllowedOrigins    []string      `mapstructure:"allowed_origins"` // Allowed Origin headers for remote HTTP/SSE
	LogLevel          string        `mapstructure:"log_level"`
	MetricsEnabled    bool          `mapstructure:"metrics_enabled"`
	MetricsHost       string        `mapstructure:"metrics_host"`
	MetricsPort       int           `mapstructure:"metrics_port"`
	StructuredLogging bool          `mapstructure:"structured_logging"`
	RequestIDHeader   string        `mapstructure:"request_id_header"`
	ShutdownTimeout   time.Duration `mapstructure:"shutdown_timeout"`
}

// AuthConfig configures authentication and authorization for remote HTTP/SSE transports.
type AuthConfig struct {
	// Enabled turns on authentication for HTTP/SSE transports. Auth is also
	// active whenever OAuth2 or Tokens is enabled, or when CORTEX_AUTH_TOKEN is set.
	Enabled bool                  `mapstructure:"enabled"`
	OAuth2  OAuth2Config          `mapstructure:"oauth2"`
	Tokens  StaticTokenAuthConfig `mapstructure:"tokens"`
}

// OAuth2Config configures Cortex as an MCP OAuth 2.1 Resource Server (RFC 9728 + JWT/JWKS/Introspection).
type OAuth2Config struct {
	Enabled               bool                `mapstructure:"enabled"`
	ResourceURL           string              `mapstructure:"resource_url"`
	Issuer                string              `mapstructure:"issuer"`
	AuthorizationServers  []string            `mapstructure:"authorization_servers"`
	JWKSURL               string              `mapstructure:"jwks_url"`
	Audience              string              `mapstructure:"audience"`
	RequiredScopes        []string            `mapstructure:"required_scopes"`
	ScopesSupported       []string            `mapstructure:"scopes_supported"`
	AllowedAlgorithms     []string            `mapstructure:"allowed_algorithms"`
	NamespaceClaim        string              `mapstructure:"namespace_claim"`
	NamespaceScopePrefix  string              `mapstructure:"namespace_scope_prefix"`
	RequireNamespaceScope bool                `mapstructure:"require_namespace_scope"`
	JWKSCacheTTL          time.Duration       `mapstructure:"jwks_cache_ttl"`
	ClockSkew             time.Duration       `mapstructure:"clock_skew"`
	HTTPTimeout           time.Duration       `mapstructure:"http_timeout"`
	Introspection         IntrospectionConfig `mapstructure:"introspection"`
}

// IntrospectionConfig configures RFC 7662 OAuth 2.0 Token Introspection for opaque tokens.
type IntrospectionConfig struct {
	Enabled         bool          `mapstructure:"enabled"`
	Endpoint        string        `mapstructure:"endpoint"`
	ClientIDEnv     string        `mapstructure:"client_id_env"`
	ClientSecretEnv string        `mapstructure:"client_secret_env"`
	CacheTTL        time.Duration `mapstructure:"cache_ttl"`
}

// StaticTokenAuthConfig configures static Bearer token / API key authentication.
// Raw secrets are loaded from environment variables (never plaintext in config.yaml)
// or verified against SHA-256 hex digests.
type StaticTokenAuthConfig struct {
	Enabled bool               `mapstructure:"enabled"`
	EnvVar  string             `mapstructure:"env_var"`
	Entries []StaticTokenEntry `mapstructure:"entries"`
}

// StaticTokenEntry defines a named static bearer token with optional namespace scoping.
type StaticTokenEntry struct {
	Name        string   `mapstructure:"name"`
	TokenEnv    string   `mapstructure:"token_env"`
	TokenSHA256 string   `mapstructure:"token_sha256"`
	Namespaces  []string `mapstructure:"namespaces"`
}

// DefaultConfig returns a Config with default values.
func DefaultConfig() *Config {
	homeDir, _ := os.UserHomeDir()
	return &Config{
		Storage: StorageConfig{
			Backend: "sqlite",
			DataDir: filepath.Join(homeDir, ".cortex", "data"),
		},
		Embedding: EmbeddingConfig{
			Provider:   "openai",
			Model:      "text-embedding-3-small",
			Dimensions: 1536,
			BatchSize:  100,
			CacheSize:  1000,
			Timeout:    120 * time.Second,
		},
		Summarization: SummarizationConfig{
			Provider:  "anthropic",
			Model:     "claude-sonnet-4-6",
			MaxTokens: 1024,
			// Explicit opt-in to what iris would otherwise apply as an
			// implicit 120s default; 0 disables the timeout.
			Timeout: 120 * time.Second,
		},
		Conversation: ConversationConfig{
			AutoSummarizeThreshold: 50,
			DefaultHistoryLimit:    20,
			SemanticSearchEnabled:  true,
		},
		Knowledge: KnowledgeConfig{
			DefaultChunkStrategy:  "sentence",
			DefaultChunkMaxTokens: 512,
			DefaultChunkOverlap:   50,
			DefaultSearchTopK:     5,
		},
		Context: ContextConfig{
			TTLCleanupInterval:   60 * time.Second,
			HistoryRetentionDays: 30,
		},
		Entity: EntityConfig{
			ExtractionMode:               "full",
			ExtractionModel:              "claude-haiku-4-5",
			ExtractionBatchSize:          10,
			ExtractionInterval:           5 * time.Second,
			SampleRate:                   1.0,
			WhitelistKeywords:            []string{},
			SummaryRegenerationThreshold: 5,
			MinConfidence:                0.5,
			MinMentionsToKeep:            1,
			AliasFuzzyThreshold:          0.85,
			ExtractionMaxAttempts:        5,
			ExtractionBackoff:            "exponential",
			ExtractionDeadLetterPolicy:   "retain",
			ExtractionTimeout:            120 * time.Second,
		},
		Retention: RetentionConfig{
			ConversationRetentionDays: 0, // 0 = no auto-delete
			EntityStaleDays:           0, // 0 = no auto-prune
			ContextRunRetentionDays:   30,
			GCInterval:                24 * time.Hour,
		},
		Voice: VoiceConfig{
			TranscriptStorageEnabled: false, // Explicit opt-in by default
			TranscriptRetentionDays:  0,     // 0 = no voice-specific auto-delete
		},
		Namespace: NamespaceConfig{
			AllowedNamespaces: []string{}, // Empty = allow all
		},
		Server: ServerConfig{
			Transport:         "stdio",
			Host:              "127.0.0.1",
			Port:              9810,
			HTTPEndpoint:      "/mcp",
			Stateless:         false,
			AllowedOrigins:    []string{},
			LogLevel:          "info",
			MetricsEnabled:    true,
			MetricsHost:       "127.0.0.1",
			MetricsPort:       9811,
			StructuredLogging: true,
			RequestIDHeader:   "X-PetalFlow-Request-ID",
			ShutdownTimeout:   30 * time.Second,
		},
		Auth: AuthConfig{
			Enabled: false,
			OAuth2: OAuth2Config{
				Enabled:      false,
				JWKSCacheTTL: 5 * time.Minute,
				ClockSkew:    30 * time.Second,
				HTTPTimeout:  10 * time.Second,
				Introspection: IntrospectionConfig{
					Enabled:         false,
					ClientIDEnv:     "CORTEX_OAUTH_CLIENT_ID",
					ClientSecretEnv: "CORTEX_OAUTH_CLIENT_SECRET",
				},
			},
			Tokens: StaticTokenAuthConfig{
				Enabled: false,
				EnvVar:  "CORTEX_AUTH_TOKEN",
			},
		},
	}
}

// Load loads configuration from file and environment variables.
func Load(configPath string) (*Config, error) {
	cfg := DefaultConfig()

	v := viper.New()
	v.SetConfigType("yaml")

	// Set defaults from default config
	setViperDefaults(v, cfg)

	// If config path provided, use it (but only if it exists)
	if configPath != "" {
		if _, err := os.Stat(configPath); err == nil {
			v.SetConfigFile(configPath)
		}
		// If file doesn't exist, we'll just use defaults
	} else {
		// Look in default locations
		homeDir, _ := os.UserHomeDir()
		v.AddConfigPath(filepath.Join(homeDir, ".cortex"))
		v.AddConfigPath(".")
		v.SetConfigName("config")
	}

	// Environment variable overrides
	v.SetEnvPrefix("CORTEX")
	v.AutomaticEnv()

	// Read config file (ignore if not found)
	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			// Only return error for actual read errors, not missing files
			if !os.IsNotExist(err) {
				return nil, err
			}
		}
	}

	// Unmarshal into config struct
	if err := v.Unmarshal(cfg); err != nil {
		return nil, err
	}

	// Fail fast on bad values with actionable messages rather than late,
	// opaque failures (or ticker panics) at runtime.
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func setViperDefaults(v *viper.Viper, cfg *Config) {
	v.SetDefault("storage.backend", cfg.Storage.Backend)
	v.SetDefault("storage.data_dir", cfg.Storage.DataDir)
	v.SetDefault("storage.pool_max_conns", cfg.Storage.PoolMaxConns)
	v.SetDefault("storage.pool_min_conns", cfg.Storage.PoolMinConns)
	v.SetDefault("embedding.provider", cfg.Embedding.Provider)
	v.SetDefault("embedding.model", cfg.Embedding.Model)
	v.SetDefault("embedding.dimensions", cfg.Embedding.Dimensions)
	v.SetDefault("embedding.batch_size", cfg.Embedding.BatchSize)
	v.SetDefault("embedding.cache_size", cfg.Embedding.CacheSize)
	v.SetDefault("embedding.timeout", cfg.Embedding.Timeout)
	v.SetDefault("summarization.provider", cfg.Summarization.Provider)
	v.SetDefault("summarization.model", cfg.Summarization.Model)
	v.SetDefault("summarization.max_tokens", cfg.Summarization.MaxTokens)
	v.SetDefault("summarization.timeout", cfg.Summarization.Timeout)
	v.SetDefault("conversation.auto_summarize_threshold", cfg.Conversation.AutoSummarizeThreshold)
	v.SetDefault("conversation.default_history_limit", cfg.Conversation.DefaultHistoryLimit)
	v.SetDefault("conversation.semantic_search_enabled", cfg.Conversation.SemanticSearchEnabled)
	v.SetDefault("knowledge.default_chunk_strategy", cfg.Knowledge.DefaultChunkStrategy)
	v.SetDefault("knowledge.default_chunk_max_tokens", cfg.Knowledge.DefaultChunkMaxTokens)
	v.SetDefault("knowledge.default_chunk_overlap", cfg.Knowledge.DefaultChunkOverlap)
	v.SetDefault("knowledge.default_search_top_k", cfg.Knowledge.DefaultSearchTopK)
	v.SetDefault("context.ttl_cleanup_interval", cfg.Context.TTLCleanupInterval)
	v.SetDefault("context.history_retention_days", cfg.Context.HistoryRetentionDays)
	v.SetDefault("entity.extraction_mode", cfg.Entity.ExtractionMode)
	v.SetDefault("entity.extraction_model", cfg.Entity.ExtractionModel)
	v.SetDefault("entity.extraction_batch_size", cfg.Entity.ExtractionBatchSize)
	v.SetDefault("entity.extraction_interval", cfg.Entity.ExtractionInterval)
	v.SetDefault("entity.sample_rate", cfg.Entity.SampleRate)
	v.SetDefault("entity.summary_regeneration_threshold", cfg.Entity.SummaryRegenerationThreshold)
	v.SetDefault("entity.min_confidence", cfg.Entity.MinConfidence)
	v.SetDefault("entity.min_mentions_to_keep", cfg.Entity.MinMentionsToKeep)
	v.SetDefault("entity.alias_fuzzy_threshold", cfg.Entity.AliasFuzzyThreshold)
	v.SetDefault("entity.extraction_max_attempts", cfg.Entity.ExtractionMaxAttempts)
	v.SetDefault("entity.extraction_backoff", cfg.Entity.ExtractionBackoff)
	v.SetDefault("entity.extraction_dead_letter_policy", cfg.Entity.ExtractionDeadLetterPolicy)
	v.SetDefault("entity.extraction_timeout", cfg.Entity.ExtractionTimeout)
	v.SetDefault("retention.conversation_retention_days", cfg.Retention.ConversationRetentionDays)
	v.SetDefault("retention.entity_stale_days", cfg.Retention.EntityStaleDays)
	v.SetDefault("retention.context_run_retention_days", cfg.Retention.ContextRunRetentionDays)
	v.SetDefault("retention.gc_interval", cfg.Retention.GCInterval)
	v.SetDefault("voice.transcript_storage_enabled", cfg.Voice.TranscriptStorageEnabled)
	v.SetDefault("voice.transcript_retention_days", cfg.Voice.TranscriptRetentionDays)
	v.SetDefault("namespace.allowed_namespaces", cfg.Namespace.AllowedNamespaces)
	v.SetDefault("server.transport", cfg.Server.Transport)
	v.SetDefault("server.host", cfg.Server.Host)
	v.SetDefault("server.port", cfg.Server.Port)
	v.SetDefault("server.http_endpoint", cfg.Server.HTTPEndpoint)
	v.SetDefault("server.stateless", cfg.Server.Stateless)
	v.SetDefault("server.tls_cert_file", cfg.Server.TLSCertFile)
	v.SetDefault("server.tls_key_file", cfg.Server.TLSKeyFile)
	v.SetDefault("server.allowed_origins", cfg.Server.AllowedOrigins)
	v.SetDefault("server.log_level", cfg.Server.LogLevel)
	v.SetDefault("server.metrics_enabled", cfg.Server.MetricsEnabled)
	v.SetDefault("server.metrics_host", cfg.Server.MetricsHost)
	v.SetDefault("server.metrics_port", cfg.Server.MetricsPort)
	v.SetDefault("server.structured_logging", cfg.Server.StructuredLogging)
	v.SetDefault("server.request_id_header", cfg.Server.RequestIDHeader)
	v.SetDefault("server.shutdown_timeout", cfg.Server.ShutdownTimeout)
	v.SetDefault("auth.enabled", cfg.Auth.Enabled)
	v.SetDefault("auth.oauth2.enabled", cfg.Auth.OAuth2.Enabled)
	v.SetDefault("auth.oauth2.jwks_cache_ttl", cfg.Auth.OAuth2.JWKSCacheTTL)
	v.SetDefault("auth.oauth2.clock_skew", cfg.Auth.OAuth2.ClockSkew)
	v.SetDefault("auth.oauth2.http_timeout", cfg.Auth.OAuth2.HTTPTimeout)
	v.SetDefault("auth.oauth2.introspection.enabled", cfg.Auth.OAuth2.Introspection.Enabled)
	v.SetDefault("auth.oauth2.introspection.client_id_env", cfg.Auth.OAuth2.Introspection.ClientIDEnv)
	v.SetDefault("auth.oauth2.introspection.client_secret_env", cfg.Auth.OAuth2.Introspection.ClientSecretEnv)
	v.SetDefault("auth.oauth2.introspection.cache_ttl", cfg.Auth.OAuth2.Introspection.CacheTTL)
	v.SetDefault("auth.tokens.enabled", cfg.Auth.Tokens.Enabled)
	v.SetDefault("auth.tokens.env_var", cfg.Auth.Tokens.EnvVar)
}
