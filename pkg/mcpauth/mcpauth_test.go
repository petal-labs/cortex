package mcpauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// --- Test JWT / JWK / HTTP helpers ---

type testKeySet struct {
	rsaKey *rsa.PrivateKey
	ec256  *ecdsa.PrivateKey
	ec384  *ecdsa.PrivateKey
	ec521  *ecdsa.PrivateKey
	edPriv ed25519.PrivateKey
	edPub  ed25519.PublicKey
}

func newTestKeySet(t *testing.T) *testKeySet {
	t.Helper()

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	ec256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p256 key: %v", err)
	}
	ec384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p384 key: %v", err)
	}
	ec521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatalf("generate p521 key: %v", err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}

	return &testKeySet{
		rsaKey: rsaKey,
		ec256:  ec256,
		ec384:  ec384,
		ec521:  ec521,
		edPriv: edPriv,
		edPub:  edPub,
	}
}

func rsaJWK(kid string, pub *rsa.PublicKey) map[string]any {
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	return map[string]any{
		"kty": "RSA",
		"use": "sig",
		"kid": kid,
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(eBytes),
	}
}

func ecJWK(kid, crv string, pub *ecdsa.PublicKey) map[string]any {
	size := (pub.Curve.Params().BitSize + 7) / 8
	xBuf := make([]byte, size)
	yBuf := make([]byte, size)
	pub.X.FillBytes(xBuf)
	pub.Y.FillBytes(yBuf)
	return map[string]any{
		"kty": "EC",
		"use": "sig",
		"kid": kid,
		"crv": crv,
		"x":   base64.RawURLEncoding.EncodeToString(xBuf),
		"y":   base64.RawURLEncoding.EncodeToString(yBuf),
	}
}

func edJWK(kid string, pub ed25519.PublicKey) map[string]any {
	return map[string]any{
		"kty": "OKP",
		"use": "sig",
		"kid": kid,
		"crv": "Ed25519",
		"x":   base64.RawURLEncoding.EncodeToString(pub),
	}
}

func signTestJWT(t *testing.T, header map[string]any, claims map[string]any, signer any) string {
	t.Helper()

	hdrJSON, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}

	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." +
		base64.RawURLEncoding.EncodeToString(payloadJSON)

	alg, _ := header["alg"].(string)
	var sig []byte

	switch alg {
	case "RS256":
		h := sha256.Sum256([]byte(signingInput))
		sig, err = rsa.SignPKCS1v15(rand.Reader, signer.(*rsa.PrivateKey), crypto.SHA256, h[:])
	case "PS256":
		h := sha256.Sum256([]byte(signingInput))
		sig, err = rsa.SignPSS(rand.Reader, signer.(*rsa.PrivateKey), crypto.SHA256, h[:], &rsa.PSSOptions{
			SaltLength: rsa.PSSSaltLengthEqualsHash,
			Hash:       crypto.SHA256,
		})
	case "ES256", "ES384", "ES512":
		var digest []byte
		var keySize int
		switch alg {
		case "ES256":
			h := sha256.Sum256([]byte(signingInput))
			digest, keySize = h[:], 32
		case "ES384":
			h := sha512.Sum384([]byte(signingInput))
			digest, keySize = h[:], 48
		case "ES512":
			h := sha512.Sum512([]byte(signingInput))
			digest, keySize = h[:], 66
		}
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, signer.(*ecdsa.PrivateKey), digest)
		if err == nil {
			sig = make([]byte, 2*keySize)
			r.FillBytes(sig[:keySize])
			s.FillBytes(sig[keySize:])
		}
	case "EdDSA":
		sig = ed25519.Sign(signer.(ed25519.PrivateKey), []byte(signingInput))
	case "none":
		sig = nil
	default:
		sig = []byte("fake-sig")
	}
	if err != nil {
		t.Fatalf("sign %s jwt: %v", alg, err)
	}

	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func handlerHTTPClient(h http.Handler) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec.Result(), nil
		}),
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// --- Config Validation Tests ---

func TestConfigValidate(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig should be valid: %v", err)
	}

	bad := DefaultConfig()
	bad.Enabled = true
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "enabled is true") {
		t.Errorf("expected enabled-without-mechanism error, got %v", err)
	}

	badAlg := DefaultConfig()
	badAlg.OAuth2.Enabled = true
	badAlg.OAuth2.Issuer = "https://idp.example.com"
	badAlg.OAuth2.AllowedAlgorithms = []string{"HS256"}
	if err := badAlg.Validate(); err == nil || !strings.Contains(err.Error(), "HS256") {
		t.Errorf("expected HS256 rejection, got %v", err)
	}
}

// --- Static Bearer Token Tests ---

func TestStaticTokenAuthenticator_EnvAndEntries(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", "root-secret-token")
	t.Setenv("TEAM_A_TOKEN", "team-a-secret")

	hashedSecret := "hashed-team-b-secret"
	cfg := &StaticTokenConfig{
		Enabled: true,
		EnvVar:  "MCP_AUTH_TOKEN",
		Entries: []StaticTokenEntry{
			{
				Name:       "team-a-bot",
				TokenEnv:   "TEAM_A_TOKEN",
				Namespaces: []string{"team-a", "shared"},
			},
			{
				Name:        "team-b-bot",
				TokenSHA256: HashToken(hashedSecret),
				Namespaces:  []string{"team-b"},
			},
		},
	}

	auth, err := NewStaticTokenAuthenticator(cfg, false)
	if err != nil {
		t.Fatalf("NewStaticTokenAuthenticator failed: %v", err)
	}

	p, err := auth.Authenticate(context.Background(), "root-secret-token")
	if err != nil {
		t.Fatalf("expected root token to authenticate: %v", err)
	}
	if p.AuthMethod != "static_token" || p.NamespaceScoped {
		t.Errorf("unexpected root principal: %+v", p)
	}

	p, err = auth.Authenticate(context.Background(), "team-a-secret")
	if err != nil {
		t.Fatalf("expected team-a token to authenticate: %v", err)
	}
	if p.Subject != "team-a-bot" || !p.NamespaceScoped {
		t.Errorf("unexpected team-a principal: %+v", p)
	}
	if !p.AllowsNamespace("team-a") || !p.AllowsNamespace("shared") || p.AllowsNamespace("team-b") {
		t.Errorf("unexpected namespace permissions for team-a: %+v", p.AllowedNamespaces)
	}

	p, err = auth.Authenticate(context.Background(), hashedSecret)
	if err != nil {
		t.Fatalf("expected hashed token to authenticate: %v", err)
	}
	if p.Subject != "team-b-bot" || !p.AllowsNamespace("team-b") || p.AllowsNamespace("team-a") {
		t.Errorf("unexpected team-b principal: %+v", p)
	}

	if _, err := auth.Authenticate(context.Background(), "wrong-token"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("expected ErrInvalidToken for wrong token, got %v", err)
	}
}

func TestStaticTokenAuthenticator_MissingEnvFailsFast(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", "")
	_, err := NewStaticTokenAuthenticator(&StaticTokenConfig{
		Enabled: true,
		EnvVar:  "MCP_AUTH_TOKEN",
	}, false)
	if err == nil || !strings.Contains(err.Error(), "MCP_AUTH_TOKEN") {
		t.Fatalf("expected error naming MCP_AUTH_TOKEN, got %v", err)
	}
}

func TestNew_ImplicitEnvTokenAndCustomRealm(t *testing.T) {
	t.Setenv("MCP_AUTH_TOKEN", "implicit-secret")

	cfg := DefaultConfig()
	cfg.Realm = "standalone-mcp"
	authenticator, enabled, err := New(&cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if !enabled || authenticator == nil || !authenticator.StaticTokensEnabled() {
		t.Fatalf("expected implicit MCP_AUTH_TOKEN to enable static token auth")
	}
	if authenticator.Realm() != "standalone-mcp" {
		t.Errorf("Realm = %q, want standalone-mcp", authenticator.Realm())
	}

	protected := Middleware(authenticator, "/mcp")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("WWW-Authenticate"), `realm="standalone-mcp"`) {
		t.Errorf("expected custom realm in WWW-Authenticate: %q", rec.Header().Get("WWW-Authenticate"))
	}
}

// --- OAuth 2.1 JWT / JWKS Tests ---

func TestOAuth2Authenticator_AlgorithmsAndClaims(t *testing.T) {
	keys := newTestKeySet(t)

	jwksHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{
				rsaJWK("rsa-1", &keys.rsaKey.PublicKey),
				ecJWK("ec-256", "P-256", &keys.ec256.PublicKey),
				ecJWK("ec-384", "P-384", &keys.ec384.PublicKey),
				ecJWK("ec-521", "P-521", &keys.ec521.PublicKey),
				edJWK("ed-1", keys.edPub),
			},
		})
	})

	cfg := &OAuth2Config{
		Enabled:              true,
		Issuer:               "https://auth.example.com",
		ResourceURL:          "https://server.example.com/mcp",
		JWKSURL:              "https://auth.example.com/jwks.json",
		RequiredScopes:       []string{"mcp:read"},
		NamespaceClaim:       "namespaces",
		NamespaceScopePrefix: "ns:",
		ClockSkew:            30 * time.Second,
	}

	oauth, err := NewOAuth2Authenticator(cfg)
	if err != nil {
		t.Fatalf("NewOAuth2Authenticator failed: %v", err)
	}
	oauth.SetHTTPClient(handlerHTTPClient(jwksHandler))

	now := time.Now()
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":        "https://auth.example.com",
			"sub":        "user-123",
			"aud":        "https://server.example.com/mcp",
			"exp":        now.Add(5 * time.Minute).Unix(),
			"nbf":        now.Add(-1 * time.Minute).Unix(),
			"scope":      "mcp:read ns:from-scope",
			"namespaces": []string{"from-claim"},
		}
	}

	algTests := []struct {
		alg    string
		kid    string
		signer any
	}{
		{"RS256", "rsa-1", keys.rsaKey},
		{"PS256", "rsa-1", keys.rsaKey},
		{"ES256", "ec-256", keys.ec256},
		{"ES384", "ec-384", keys.ec384},
		{"ES512", "ec-521", keys.ec521},
		{"EdDSA", "ed-1", keys.edPriv},
	}

	for _, tc := range algTests {
		t.Run(tc.alg, func(t *testing.T) {
			tok := signTestJWT(t, map[string]any{"alg": tc.alg, "kid": tc.kid, "typ": "JWT"}, baseClaims(), tc.signer)
			p, err := oauth.Authenticate(context.Background(), tok)
			if err != nil {
				t.Fatalf("Authenticate(%s) failed: %v", tc.alg, err)
			}
			if p.Subject != "user-123" || p.AuthMethod != "oauth2" {
				t.Errorf("unexpected principal: %+v", p)
			}
			if !p.NamespaceScoped || !p.AllowsNamespace("from-claim") || !p.AllowsNamespace("from-scope") || p.AllowsNamespace("other") {
				t.Errorf("unexpected namespace scoping: %+v", p.AllowedNamespaces)
			}
		})
	}

	t.Run("array audience accepted", func(t *testing.T) {
		c := baseClaims()
		c["aud"] = []string{"https://other.example.com", "https://server.example.com/mcp"}
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256"}, c, keys.ec256)
		if _, err := oauth.Authenticate(context.Background(), tok); err != nil {
			t.Fatalf("expected array aud to pass: %v", err)
		}
	})

	t.Run("expired token rejected", func(t *testing.T) {
		c := baseClaims()
		c["exp"] = now.Add(-2 * time.Minute).Unix()
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256"}, c, keys.ec256)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for expired token, got %v", err)
		}
	})

	t.Run("future nbf rejected", func(t *testing.T) {
		c := baseClaims()
		c["nbf"] = now.Add(2 * time.Minute).Unix()
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256"}, c, keys.ec256)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for future nbf, got %v", err)
		}
	})

	t.Run("wrong issuer rejected", func(t *testing.T) {
		c := baseClaims()
		c["iss"] = "https://evil.example.com"
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256"}, c, keys.ec256)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for wrong issuer, got %v", err)
		}
	})

	t.Run("wrong audience rejected", func(t *testing.T) {
		c := baseClaims()
		c["aud"] = "https://different.example.com/mcp"
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256"}, c, keys.ec256)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for wrong aud, got %v", err)
		}
	})

	t.Run("alg none rejected", func(t *testing.T) {
		tok := signTestJWT(t, map[string]any{"alg": "none"}, baseClaims(), nil)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for alg=none, got %v", err)
		}
	})

	t.Run("HS256 algorithm confusion rejected", func(t *testing.T) {
		tok := signTestJWT(t, map[string]any{"alg": "HS256", "kid": "rsa-1"}, baseClaims(), nil)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for HS256, got %v", err)
		}
	})

	t.Run("unsupported crit header rejected", func(t *testing.T) {
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256", "crit": []string{"exp-ext"}}, baseClaims(), keys.ec256)
		if _, err := oauth.Authenticate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("expected ErrInvalidToken for crit header, got %v", err)
		}
	})

	t.Run("missing required scope returns InsufficientScopeError", func(t *testing.T) {
		c := baseClaims()
		c["scope"] = "other:scope"
		tok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-256"}, c, keys.ec256)
		_, err := oauth.Authenticate(context.Background(), tok)
		var scopeErr *InsufficientScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected InsufficientScopeError, got %v", err)
		}
	})
}

func TestOAuth2Authenticator_OIDCDiscoveryAndKeyRotation(t *testing.T) {
	keys1 := newTestKeySet(t)
	keys2 := newTestKeySet(t)

	const issuerURL = "https://idp.example.com"
	var rotated atomic.Bool
	var mux http.ServeMux

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":   issuerURL,
			"jwks_uri": issuerURL + "/jwks.json",
		})
	})
	mux.HandleFunc("/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		klist := []any{ecJWK("k1", "P-256", &keys1.ec256.PublicKey)}
		if rotated.Load() {
			klist = append(klist, ecJWK("k2", "P-256", &keys2.ec256.PublicKey))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": klist})
	})

	oauth, err := NewOAuth2Authenticator(&OAuth2Config{
		Enabled: true,
		Issuer:  issuerURL,
	})
	if err != nil {
		t.Fatalf("NewOAuth2Authenticator failed: %v", err)
	}
	oauth.SetHTTPClient(handlerHTTPClient(&mux))

	claims := map[string]any{
		"iss": issuerURL,
		"sub": "alice",
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	}

	tok1 := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "k1"}, claims, keys1.ec256)
	if _, err := oauth.Authenticate(context.Background(), tok1); err != nil {
		t.Fatalf("k1 auth failed: %v", err)
	}

	rotated.Store(true)
	tok2 := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "k2"}, claims, keys2.ec256)
	p, err := oauth.Authenticate(context.Background(), tok2)
	if err != nil {
		t.Fatalf("k2 auth after rotation failed: %v", err)
	}
	if p.Subject != "alice" {
		t.Errorf("expected subject alice, got %q", p.Subject)
	}
}

func TestOAuth2Authenticator_Introspection(t *testing.T) {
	t.Setenv("TEST_INTROSPECT_ID", "mcp-rs")
	t.Setenv("TEST_INTROSPECT_SECRET", "rs-secret")

	var hits atomic.Int32
	introspectHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		user, pass, ok := r.BasicAuth()
		if !ok || user != "mcp-rs" || pass != "rs-secret" {
			http.Error(w, "unauthorized client", http.StatusUnauthorized)
			return
		}
		_ = r.ParseForm()
		if r.FormValue("token") == "opaque-valid-token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"active":     true,
				"sub":        "service-worker",
				"scope":      "mcp:read mcp:write",
				"exp":        time.Now().Add(5 * time.Minute).Unix(),
				"namespaces": []string{"prod"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"active": false})
	})

	oauth, err := NewOAuth2Authenticator(&OAuth2Config{
		Enabled:        true,
		RequiredScopes: []string{"mcp:read"},
		NamespaceClaim: "namespaces",
		Introspection: IntrospectionConfig{
			Enabled:         true,
			Endpoint:        "https://idp.example.com/introspect",
			ClientIDEnv:     "TEST_INTROSPECT_ID",
			ClientSecretEnv: "TEST_INTROSPECT_SECRET",
			CacheTTL:        time.Minute,
		},
	})
	if err != nil {
		t.Fatalf("NewOAuth2Authenticator failed: %v", err)
	}
	oauth.SetHTTPClient(handlerHTTPClient(introspectHandler))

	p, err := oauth.Authenticate(context.Background(), "opaque-valid-token")
	if err != nil {
		t.Fatalf("opaque token failed: %v", err)
	}
	if p.Subject != "service-worker" || p.AuthMethod != "introspection" || !p.AllowsNamespace("prod") || p.AllowsNamespace("dev") {
		t.Errorf("unexpected principal: %+v", p)
	}

	if _, err := oauth.Authenticate(context.Background(), "opaque-valid-token"); err != nil {
		t.Fatalf("cached opaque token failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("expected 1 introspection call due to caching, got %d", hits.Load())
	}

	if _, err := oauth.Authenticate(context.Background(), "opaque-revoked"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("expected ErrInvalidToken for inactive token, got %v", err)
	}
}

// --- HTTP Guard, CORS/Origin, and Standalone RemoteServer Tests ---

func TestOriginCORSMiddleware_DNSRebindingAndCORSGuard(t *testing.T) {
	downstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate downstream library setting wildcard CORS
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	handler := OriginCORSMiddleware("127.0.0.1:9810", nil)(downstream)

	t.Run("blocks non-loopback Host header when bound to loopback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://evil.example:9810/mcp", nil)
		req.Host = "evil.example:9810"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("strips wildcard CORS when no Origin sent", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9810/mcp", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("expected wildcard ACAO stripped, got %q", got)
		}
	})

	t.Run("reflects loopback Origin instead of wildcard", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9810/mcp", nil)
		req.Header.Set("Origin", "http://localhost:3000")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
			t.Errorf("ACAO = %q, want http://localhost:3000", got)
		}
	})
}

func TestStandaloneRemoteServer_WithOAuth2AndStaticToken(t *testing.T) {
	keys := newTestKeySet(t)
	jwksHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{ecJWK("ec-1", "P-256", &keys.ec256.PublicKey)},
		})
	})

	// Create a completely standalone mark3labs/mcp-go server (no Cortex engines).
	mcpSrv := mcpserver.NewMCPServer("standalone-demo", "1.0.0", mcpserver.WithToolCapabilities(false))
	mcpSrv.AddTool(
		mcp.NewTool("whoami", mcp.WithDescription("Return authenticated caller subject")),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			p, ok := PrincipalFromContext(ctx)
			if !ok {
				return mcp.NewToolResultError("unauthenticated"), nil
			}
			return mcp.NewToolResultText(p.AuthMethod + ":" + p.Subject), nil
		},
	)

	t.Setenv("DEMO_MCP_TOKEN", "demo-static-secret")
	authCfg := DefaultConfig()
	authCfg.Enabled = true
	authCfg.OAuth2 = OAuth2Config{
		Enabled:        true,
		ResourceURL:    "https://demo.example.com/mcp",
		Issuer:         "https://idp.example.com",
		JWKSURL:        "https://idp.example.com/jwks.json",
		RequiredScopes: []string{"demo:call"},
	}
	authCfg.Tokens = StaticTokenConfig{
		Enabled: true,
		EnvVar:  "DEMO_MCP_TOKEN",
	}

	authenticator, enabled, err := New(&authCfg)
	if err != nil || !enabled {
		t.Fatalf("New failed: enabled=%v err=%v", enabled, err)
	}
	authenticator.SetHTTPClient(handlerHTTPClient(jwksHandler))

	remote, err := NewRemoteServer(mcpSrv, &RemoteConfig{
		Transport:       "http",
		Addr:            "0.0.0.0:0",
		EndpointPath:    "/mcp",
		Stateless:       true,
		AllowedOrigins:  []string{"https://ui.example.com"},
		RequestIDHeader: "X-Request-ID",
		Authenticator:   authenticator,
	})
	if err != nil {
		t.Fatalf("NewRemoteServer failed: %v", err)
	}

	// RFC 9728 metadata served unauthenticated
	metaRec := httptest.NewRecorder()
	remote.Handler().ServeHTTP(metaRec, httptest.NewRequest(http.MethodGet, "https://demo.example.com/.well-known/oauth-protected-resource/mcp", nil))
	if metaRec.Code != http.StatusOK {
		t.Fatalf("metadata status = %d, want 200", metaRec.Code)
	}

	// Call tool via OAuth2 JWT
	jwtTok := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-1"}, map[string]any{
		"iss":   "https://idp.example.com",
		"aud":   "https://demo.example.com/mcp",
		"sub":   "user-oauth",
		"exp":   time.Now().Add(5 * time.Minute).Unix(),
		"scope": "demo:call",
	}, keys.ec256)

	callWhoami := func(token string) string {
		t.Helper()
		ctx := context.Background()
		c, err := client.NewStreamableHttpClient(
			"https://demo.example.com/mcp",
			transport.WithHTTPBasicClient(handlerHTTPClient(remote.Handler())),
			transport.WithHTTPHeaders(map[string]string{"Authorization": "Bearer " + token}),
		)
		if err != nil {
			t.Fatalf("NewStreamableHttpClient: %v", err)
		}
		defer c.Close()
		if err := c.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		initReq := mcp.InitializeRequest{}
		initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
		initReq.Params.ClientInfo = mcp.Implementation{Name: "test", Version: "1.0.0"}
		if _, err := c.Initialize(ctx, initReq); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		res, err := c.CallTool(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "whoami"}})
		if err != nil || res.IsError || len(res.Content) == 0 {
			t.Fatalf("whoami failed: err=%v res=%+v", err, res)
		}
		tc, ok := res.Content[0].(mcp.TextContent)
		if !ok {
			t.Fatalf("unexpected content type %T", res.Content[0])
		}
		return tc.Text
	}

	if got := callWhoami(jwtTok); got != "oauth2:user-oauth" {
		t.Errorf("whoami(jwt) = %q, want oauth2:user-oauth", got)
	}
	if got := callWhoami("demo-static-secret"); got != "static_token:env:DEMO_MCP_TOKEN" {
		t.Errorf("whoami(static) = %q, want static_token:env:DEMO_MCP_TOKEN", got)
	}
}
