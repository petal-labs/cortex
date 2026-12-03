package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/petal-labs/cortex/v2/internal/config"
	"github.com/petal-labs/cortex/v2/pkg/mcpauth"
)

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt *handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func inProcessClient(h http.Handler) *http.Client {
	return &http.Client{Transport: &handlerRoundTripper{handler: h}}
}

func newTestMCPClient(t *testing.T, handler http.Handler, endpointURL string, headers map[string]string) *client.Client {
	t.Helper()
	opts := []transport.StreamableHTTPCOption{
		transport.WithHTTPBasicClient(inProcessClient(handler)),
	}
	if len(headers) > 0 {
		opts = append(opts, transport.WithHTTPHeaders(headers))
	}
	c, err := client.NewStreamableHttpClient(endpointURL, opts...)
	if err != nil {
		t.Fatalf("NewStreamableHttpClient failed: %v", err)
	}
	return c
}

func signES256JWT(t *testing.T, key *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": kid, "typ": "JWT"})
	payloadJSON, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	h := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		t.Fatalf("sign ES256: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func ec256JWK(kid string, pub *ecdsa.PublicKey) map[string]any {
	xBuf := make([]byte, 32)
	yBuf := make([]byte, 32)
	pub.X.FillBytes(xBuf)
	pub.Y.FillBytes(yBuf)
	return map[string]any{
		"kty": "EC",
		"use": "sig",
		"kid": kid,
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(xBuf),
		"y":   base64.RawURLEncoding.EncodeToString(yBuf),
	}
}

func TestStreamableHTTP_StaticBearerTokenAndNamespaceScoping(t *testing.T) {
	t.Setenv("TEAM_A_TOKEN", "secret-team-a")
	srv := testServer(t, "")

	authenticator, enabled, err := mcpauth.New(&config.AuthConfig{
		Enabled: true,
		Tokens: config.StaticTokenAuthConfig{
			Enabled: true,
			Entries: []config.StaticTokenEntry{
				{
					Name:       "team-a-agent",
					TokenEnv:   "TEAM_A_TOKEN",
					Namespaces: []string{"team-a"},
				},
			},
		},
	})
	if err != nil || !enabled {
		t.Fatalf("NewFromConfig failed: enabled=%v err=%v", enabled, err)
	}

	remote, err := srv.NewRemoteServer(&HTTPConfig{
		Transport:       "http",
		Addr:            "127.0.0.1:0",
		EndpointPath:    "/mcp",
		RequestIDHeader: "X-PetalFlow-Request-ID",
		Authenticator:   authenticator,
	})
	if err != nil {
		t.Fatalf("NewRemoteServer failed: %v", err)
	}

	// 1. Unauthenticated request rejected with 401 + WWW-Authenticate
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9810/mcp", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PetalFlow-Request-ID", "req-42")
	remote.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	if rec.Header().Get("X-PetalFlow-Request-ID") != "req-42" {
		t.Errorf("expected request ID echoed, got %q", rec.Header().Get("X-PetalFlow-Request-ID"))
	}
	if !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer ") {
		t.Errorf("expected Bearer WWW-Authenticate header, got %q", rec.Header().Get("WWW-Authenticate"))
	}

	// 2. Authenticated MCP client over Streamable HTTP
	ctx := context.Background()
	c := newTestMCPClient(t, remote.Handler(), "http://127.0.0.1:9810/mcp", map[string]string{
		"Authorization": "Bearer secret-team-a",
	})
	defer c.Close()

	if err := c.Start(ctx); err != nil {
		t.Fatalf("client Start failed: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "test-client", Version: "1.0.0"}
	if _, err := c.Initialize(ctx, initReq); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	toolsRes, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(toolsRes.Tools) != 22 {
		t.Errorf("expected 22 tools, got %d", len(toolsRes.Tools))
	}

	// Allowed namespace "team-a" succeeds
	setRes, err := c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "context_set",
			Arguments: map[string]any{
				"namespace": "team-a",
				"key":       "greeting",
				"value":     "hello-remote",
			},
		},
	})
	if err != nil {
		t.Fatalf("context_set RPC failed: %v", err)
	}
	if setRes.IsError {
		t.Fatalf("context_set returned tool error: %+v", setRes.Content)
	}

	// Verify stored value via context_get
	getRes, err := c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "context_get",
			Arguments: map[string]any{
				"namespace": "team-a",
				"key":       "greeting",
			},
		},
	})
	if err != nil || getRes.IsError {
		t.Fatalf("context_get failed: err=%v res=%+v", err, getRes)
	}

	// Disallowed namespace "team-b" returns MCP tool error
	deniedRes, err := c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "context_set",
			Arguments: map[string]any{
				"namespace": "team-b",
				"key":       "secret",
				"value":     "nope",
			},
		},
	})
	if err != nil {
		t.Fatalf("denied context_set RPC error: %v", err)
	}
	if !deniedRes.IsError {
		t.Fatalf("expected tool error for disallowed namespace team-b")
	}
}

func TestStreamableHTTP_OAuth2JWTAndMetadata(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	jwksHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{ec256JWK("kid-1", &key.PublicKey)},
		})
	})

	authenticator, enabled, err := mcpauth.New(&config.AuthConfig{
		Enabled: true,
		OAuth2: config.OAuth2Config{
			Enabled:        true,
			ResourceURL:    "https://cortex.example.com/mcp",
			Issuer:         "https://idp.example.com",
			JWKSURL:        "https://idp.example.com/jwks.json",
			RequiredScopes: []string{"cortex:use"},
			NamespaceClaim: "cortex_namespaces",
		},
	})
	if err != nil || !enabled {
		t.Fatalf("NewFromConfig failed: enabled=%v err=%v", enabled, err)
	}
	authenticator.SetHTTPClient(inProcessClient(jwksHandler))

	// Configure server-level AllowedNamespaces so we also verify intersection with caller claims.
	srv := testServer(t, "")
	srv.allowedNamespaces = map[string]struct{}{
		"acme":   {},
		"shared": {},
	}

	remote, err := srv.NewRemoteServer(&HTTPConfig{
		Transport:     "streamable-http",
		Addr:          "0.0.0.0:0",
		EndpointPath:  "/mcp",
		Stateless:     true,
		Authenticator: authenticator,
	})
	if err != nil {
		t.Fatalf("NewRemoteServer failed: %v", err)
	}

	// 1. RFC 9728 metadata endpoints are publicly accessible without auth
	for _, metaPath := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp",
	} {
		rec := httptest.NewRecorder()
		remote.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://cortex.example.com"+metaPath, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", metaPath, rec.Code)
		}
		var meta mcpauth.ProtectedResourceMetadata
		if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
			t.Fatalf("decode metadata from %s: %v", metaPath, err)
		}
		if meta.Resource != "https://cortex.example.com/mcp" {
			t.Errorf("%s: resource = %q", metaPath, meta.Resource)
		}
	}

	// 2. Valid OAuth2 JWT with cortex_namespaces: ["acme", "blocked-by-server"]
	jwtToken := signES256JWT(t, key, "kid-1", map[string]any{
		"iss":               "https://idp.example.com",
		"aud":               "https://cortex.example.com/mcp",
		"sub":               "oauth-user-1",
		"exp":               time.Now().Add(5 * time.Minute).Unix(),
		"scope":             "cortex:use",
		"cortex_namespaces": []string{"acme", "blocked-by-server"},
	})

	ctx := context.Background()
	c := newTestMCPClient(t, remote.Handler(), "https://cortex.example.com/mcp", map[string]string{
		"Authorization": "Bearer " + jwtToken,
	})
	defer c.Close()

	if err := c.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "oauth-client", Version: "1.0.0"}
	if _, err := c.Initialize(ctx, initReq); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	// Allowed by both server and JWT claim -> succeeds
	res, err := c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "context_set",
			Arguments: map[string]any{
				"namespace": "acme",
				"key":       "k1",
				"value":     "v1",
			},
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("acme context_set failed: err=%v res=%+v", err, res)
	}

	// Allowed by server ("shared") but NOT by JWT claim -> denied
	res, err = c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "context_set",
			Arguments: map[string]any{
				"namespace": "shared",
				"key":       "k2",
				"value":     "v2",
			},
		},
	})
	if err != nil || !res.IsError {
		t.Fatalf("expected JWT namespace restriction to block 'shared': err=%v res=%+v", err, res)
	}

	// Claimed by JWT ("blocked-by-server") but NOT in server AllowedNamespaces -> denied (no privilege escalation)
	res, err = c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "context_set",
			Arguments: map[string]any{
				"namespace": "blocked-by-server",
				"key":       "k3",
				"value":     "v3",
			},
		},
	})
	if err != nil || !res.IsError {
		t.Fatalf("expected server AllowedNamespaces to block 'blocked-by-server': err=%v res=%+v", err, res)
	}
}

func TestRemoteServer_OriginAndCORSProtection(t *testing.T) {
	t.Setenv("CORTEX_AUTH_TOKEN", "tok-cors")
	authCfg := config.DefaultConfig().Auth
	authenticator, _, err := mcpauth.New(&authCfg)
	if err != nil {
		t.Fatalf("NewFromConfig: %v", err)
	}

	srv := testServer(t, "")
	defaultRemote, err := srv.NewRemoteServer(&HTTPConfig{
		Transport:     "http",
		EndpointPath:  "/mcp",
		Authenticator: authenticator,
	})
	if err != nil {
		t.Fatalf("NewRemoteServer: %v", err)
	}

	// Untrusted external Origin blocked with 403 (DNS rebinding defense)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9810/mcp", strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Authorization", "Bearer tok-cors")
	rec := httptest.NewRecorder()
	defaultRemote.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil origin status = %d, want 403", rec.Code)
	}

	// Loopback Origin allowed by default on OPTIONS preflight without requiring Authorization
	req = httptest.NewRequest(http.MethodOptions, "http://127.0.0.1:9810/mcp", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec = httptest.NewRecorder()
	defaultRemote.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("localhost OPTIONS status = %d, want 204", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Errorf("unexpected ACAO header: %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if !strings.Contains(rec.Header().Get("Access-Control-Expose-Headers"), "WWW-Authenticate") {
		t.Errorf("expected WWW-Authenticate exposed in CORS headers: %q", rec.Header().Get("Access-Control-Expose-Headers"))
	}

	// Explicit AllowedOrigins permits configured browser origin
	explicitRemote, err := srv.NewRemoteServer(&HTTPConfig{
		Transport:      "http",
		EndpointPath:   "/mcp",
		AllowedOrigins: []string{"https://app.example.com"},
		Authenticator:  authenticator,
	})
	if err != nil {
		t.Fatalf("NewRemoteServer explicit: %v", err)
	}
	req = httptest.NewRequest(http.MethodOptions, "https://cortex.example.com/mcp", nil)
	req.Header.Set("Origin", "https://app.example.com")
	rec = httptest.NewRecorder()
	explicitRemote.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("allowed origin OPTIONS status = %d, want 204", rec.Code)
	}
}

func TestRemoteServer_SSEAuthProtection(t *testing.T) {
	t.Setenv("CORTEX_AUTH_TOKEN", "sse-secret")
	authCfg := config.DefaultConfig().Auth
	authenticator, _, err := mcpauth.New(&authCfg)
	if err != nil {
		t.Fatalf("NewFromConfig: %v", err)
	}

	srv := testServer(t, "")
	remote, err := srv.NewRemoteServer(&HTTPConfig{
		Transport:     "sse",
		Authenticator: authenticator,
	})
	if err != nil {
		t.Fatalf("NewRemoteServer sse: %v", err)
	}

	// Both /sse and /message require auth
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/sse"},
		{http.MethodPost, "/message"},
	} {
		rec := httptest.NewRecorder()
		remote.Handler().ServeHTTP(rec, httptest.NewRequest(tc.method, "http://127.0.0.1:9810"+tc.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}
}
