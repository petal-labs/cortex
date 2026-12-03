package auth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/petal-labs/cortex/v2/internal/config"
)

// ProtectedResourceMetadataPath is the RFC 9728 well-known prefix.
const ProtectedResourceMetadataPath = "/.well-known/oauth-protected-resource"

// ProtectedResourceMetadata represents RFC 9728 OAuth 2.0 Protected Resource Metadata
// required by MCP OAuth 2.1 clients to discover the authorization server.
type ProtectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers,omitempty"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// BuildProtectedResourceMetadata constructs RFC 9728 metadata for the given request
// and OAuth2 configuration.
func BuildProtectedResourceMetadata(cfg *config.OAuth2Config, r *http.Request, endpointPath string) ProtectedResourceMetadata {
	resource := strings.TrimSpace(cfg.ResourceURL)
	if resource == "" && r != nil {
		resource = requestBaseURL(r) + normalizeEndpointPath(endpointPath)
	}

	authServers := cfg.AuthorizationServers
	if len(authServers) == 0 && strings.TrimSpace(cfg.Issuer) != "" {
		authServers = []string{strings.TrimSpace(cfg.Issuer)}
	}

	scopes := cfg.ScopesSupported
	if len(scopes) == 0 && len(cfg.RequiredScopes) > 0 {
		scopes = cfg.RequiredScopes
	}

	return ProtectedResourceMetadata{
		Resource:               resource,
		AuthorizationServers:   authServers,
		ScopesSupported:        scopes,
		BearerMethodsSupported: []string{"header"},
	}
}

// MetadataURL computes the RFC 9728 resource_metadata URL advertised in WWW-Authenticate.
func MetadataURL(cfg *config.OAuth2Config, r *http.Request, endpointPath string) string {
	if cfg != nil && strings.TrimSpace(cfg.ResourceURL) != "" {
		if u, err := url.Parse(strings.TrimSpace(cfg.ResourceURL)); err == nil && u.Scheme != "" && u.Host != "" {
			suffix := strings.TrimRight(u.Path, "/")
			return u.Scheme + "://" + u.Host + ProtectedResourceMetadataPath + suffix
		}
	}

	base := requestBaseURL(r)
	if base == "" {
		return ProtectedResourceMetadataPath
	}
	suffix := strings.TrimRight(normalizeEndpointPath(endpointPath), "/")
	return base + ProtectedResourceMetadataPath + suffix
}

// ProtectedResourceMetadataHandler serves RFC 9728 Protected Resource Metadata over HTTP.
func ProtectedResourceMetadataHandler(cfg *config.OAuth2Config, endpointPath string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD, OPTIONS")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		meta := BuildProtectedResourceMetadata(cfg, r, endpointPath)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(meta)
	})
}

func requestBaseURL(r *http.Request) string {
	if r == nil || r.Host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func normalizeEndpointPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}
