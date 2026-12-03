package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/petal-labs/cortex/v2/internal/config"
)

type staticTokenRecord struct {
	name            string
	digest          [sha256.Size]byte
	namespaceScoped bool
	namespaces      []string
}

// StaticTokenAuthenticator validates static Bearer tokens / API keys in constant time.
// Raw tokens are hashed with SHA-256 at startup so plaintext secrets are not retained.
type StaticTokenAuthenticator struct {
	records []staticTokenRecord
}

// HashToken returns the lowercase hex-encoded SHA-256 digest of a raw bearer token.
// This matches the format accepted by auth.tokens.entries[].token_sha256.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// NewStaticTokenAuthenticator builds a static bearer token authenticator from config.
// When implicitEnvOnly is true, it loads only the configured env_var if set (without
// failing if unset) so setting CORTEX_AUTH_TOKEN activates auth automatically.
func NewStaticTokenAuthenticator(cfg *config.StaticTokenAuthConfig, implicitEnvOnly bool) (*StaticTokenAuthenticator, error) {
	envVar := strings.TrimSpace(cfg.EnvVar)
	if envVar == "" {
		envVar = "CORTEX_AUTH_TOKEN"
	}

	var records []staticTokenRecord

	if raw := os.Getenv(envVar); raw != "" {
		records = append(records, staticTokenRecord{
			name:   "env:" + envVar,
			digest: sha256.Sum256([]byte(raw)),
		})
	} else if !implicitEnvOnly && cfg.Enabled && len(cfg.Entries) == 0 {
		return nil, fmt.Errorf("%s environment variable is required when auth.tokens.enabled is true and auth.tokens.entries is empty", envVar)
	}

	if !implicitEnvOnly {
		for i, entry := range cfg.Entries {
			name := strings.TrimSpace(entry.Name)
			if name == "" {
				name = fmt.Sprintf("token-%d", i)
			}

			var digest [sha256.Size]byte
			switch {
			case strings.TrimSpace(entry.TokenEnv) != "":
				envName := strings.TrimSpace(entry.TokenEnv)
				val := os.Getenv(envName)
				if val == "" {
					return nil, fmt.Errorf("auth.tokens.entries[%d] (%s): environment variable %s is not set or empty", i, name, envName)
				}
				digest = sha256.Sum256([]byte(val))
			case strings.TrimSpace(entry.TokenSHA256) != "":
				decoded, err := hex.DecodeString(strings.TrimSpace(entry.TokenSHA256))
				if err != nil || len(decoded) != sha256.Size {
					return nil, fmt.Errorf("auth.tokens.entries[%d] (%s): invalid token_sha256 digest", i, name)
				}
				copy(digest[:], decoded)
			default:
				return nil, fmt.Errorf("auth.tokens.entries[%d] (%s): either token_env or token_sha256 is required", i, name)
			}

			var nsCopy []string
			if len(entry.Namespaces) > 0 {
				nsCopy = make([]string, len(entry.Namespaces))
				copy(nsCopy, entry.Namespaces)
			}

			records = append(records, staticTokenRecord{
				name:            name,
				digest:          digest,
				namespaceScoped: len(nsCopy) > 0,
				namespaces:      nsCopy,
			})
		}
	}

	if len(records) == 0 {
		return nil, nil
	}

	return &StaticTokenAuthenticator{records: records}, nil
}

// Authenticate verifies token against all configured static tokens in constant time.
func (a *StaticTokenAuthenticator) Authenticate(_ context.Context, token string) (*Principal, error) {
	if token == "" || len(a.records) == 0 {
		return nil, ErrInvalidToken
	}

	sum := sha256.Sum256([]byte(token))
	matchedIdx := -1
	for i := range a.records {
		if subtle.ConstantTimeCompare(sum[:], a.records[i].digest[:]) == 1 {
			matchedIdx = i
		}
	}

	if matchedIdx < 0 {
		return nil, ErrInvalidToken
	}

	rec := a.records[matchedIdx]
	var allowed []string
	if len(rec.namespaces) > 0 {
		allowed = make([]string, len(rec.namespaces))
		copy(allowed, rec.namespaces)
	}

	return &Principal{
		Subject:           rec.name,
		AuthMethod:        "static_token",
		NamespaceScoped:   rec.namespaceScoped,
		AllowedNamespaces: allowed,
	}, nil
}
