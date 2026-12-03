package auth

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

	"github.com/petal-labs/cortex/v2/internal/config"
)

// --- Test JWT / JWK helpers ---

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

// handlerHTTPClient routes HTTP requests directly to an http.Handler in-process
// without binding a TCP port, making tests fast and compatible with restricted sandboxes.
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

// --- Static Bearer Token Tests ---

func TestStaticTokenAuthenticator_EnvAndEntries(t *testing.T) {
	t.Setenv("CORTEX_AUTH_TOKEN", "root-secret-token")
	t.Setenv("TEAM_A_TOKEN", "team-a-secret")

	hashedSecret := "hashed-team-b-secret"
	cfg := &config.StaticTokenAuthConfig{
		Enabled: true,
		EnvVar:  "CORTEX_AUTH_TOKEN",
		Entries: []config.StaticTokenEntry{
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

	// Root env token: valid, unscoped
	p, err := auth.Authenticate(context.Background(), "root-secret-token")
	if err != nil {
		t.Fatalf("expected root token to authenticate: %v", err)
	}
	if p.AuthMethod != "static_token" || p.NamespaceScoped {
		t.Errorf("unexpected root principal: %+v", p)
	}

	// Team A token: scoped to team-a and shared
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

	// Team B hashed token: scoped to team-b
	p, err = auth.Authenticate(context.Background(), hashedSecret)
	if err != nil {
		t.Fatalf("expected hashed token to authenticate: %v", err)
	}
	if p.Subject != "team-b-bot" || !p.AllowsNamespace("team-b") || p.AllowsNamespace("team-a") {
		t.Errorf("unexpected team-b principal: %+v", p)
	}

	// Wrong token rejected
	if _, err := auth.Authenticate(context.Background(), "wrong-token"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("expected ErrInvalidToken for wrong token, got %v", err)
	}
}

func TestStaticTokenAuthenticator_MissingEnvFailsFast(t *testing.T) {
	t.Setenv("CORTEX_AUTH_TOKEN", "")
	_, err := NewStaticTokenAuthenticator(&config.StaticTokenAuthConfig{
		Enabled: true,
		EnvVar:  "CORTEX_AUTH_TOKEN",
	}, false)
	if err == nil || !strings.Contains(err.Error(), "CORTEX_AUTH_TOKEN") {
		t.Fatalf("expected error naming CORTEX_AUTH_TOKEN, got %v", err)
	}
}

func TestNewFromConfig_ImplicitEnvToken(t *testing.T) {
	t.Setenv("CORTEX_AUTH_TOKEN", "implicit-secret")

	cfg := config.DefaultConfig()
	authenticator, enabled, err := NewFromConfig(&cfg.Auth)
	if err != nil {
		t.Fatalf("NewFromConfig failed: %v", err)
	}
	if !enabled || authenticator == nil || !authenticator.StaticTokensEnabled() {
		t.Fatalf("expected implicit CORTEX_AUTH_TOKEN to enable static token auth")
	}

	if _, err := authenticator.Authenticate(context.Background(), "implicit-secret"); err != nil {
		t.Fatalf("expected implicit token to succeed: %v", err)
	}
	if _, err := authenticator.Authenticate(context.Background(), "wrong"); err == nil {
		t.Fatalf("expected wrong token to fail")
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

	cfg := &config.OAuth2Config{
		Enabled:              true,
		Issuer:               "https://auth.example.com",
		ResourceURL:          "https://cortex.example.com/mcp",
		JWKSURL:              "https://auth.example.com/jwks.json",
		RequiredScopes:       []string{"cortex:read"},
		NamespaceClaim:       "cortex_namespaces",
		NamespaceScopePrefix: "cortex:ns:",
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
			"iss":               "https://auth.example.com",
			"sub":               "user-123",
			"aud":               "https://cortex.example.com/mcp",
			"exp":               now.Add(5 * time.Minute).Unix(),
			"nbf":               now.Add(-1 * time.Minute).Unix(),
			"scope":             "cortex:read cortex:ns:from-scope",
			"cortex_namespaces": []string{"from-claim"},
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
		c["aud"] = []string{"https://other.example.com", "https://cortex.example.com/mcp"}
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

	oauth, err := NewOAuth2Authenticator(&config.OAuth2Config{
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

	// Authenticate with k1 (triggers OIDC discovery + JWKS fetch)
	tok1 := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "k1"}, claims, keys1.ec256)
	if _, err := oauth.Authenticate(context.Background(), tok1); err != nil {
		t.Fatalf("k1 auth failed: %v", err)
	}

	// Rotate key on IdP and present token signed by k2 (triggers refresh on unknown kid)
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
	t.Setenv("TEST_INTROSPECT_ID", "cortex-rs")
	t.Setenv("TEST_INTROSPECT_SECRET", "rs-secret")

	var hits atomic.Int32
	introspectHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		user, pass, ok := r.BasicAuth()
		if !ok || user != "cortex-rs" || pass != "rs-secret" {
			http.Error(w, "unauthorized client", http.StatusUnauthorized)
			return
		}
		_ = r.ParseForm()
		tok := r.FormValue("token")
		if tok == "opaque-valid-token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"active":            true,
				"sub":               "service-worker",
				"scope":             "cortex:read cortex:write",
				"exp":               time.Now().Add(5 * time.Minute).Unix(),
				"cortex_namespaces": []string{"prod"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"active": false})
	})

	oauth, err := NewOAuth2Authenticator(&config.OAuth2Config{
		Enabled:        true,
		RequiredScopes: []string{"cortex:read"},
		NamespaceClaim: "cortex_namespaces",
		Introspection: config.IntrospectionConfig{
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

	// Second call hits cache
	if _, err := oauth.Authenticate(context.Background(), "opaque-valid-token"); err != nil {
		t.Fatalf("cached opaque token failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("expected 1 introspection call due to caching, got %d", hits.Load())
	}

	// Inactive token rejected
	if _, err := oauth.Authenticate(context.Background(), "opaque-revoked"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("expected ErrInvalidToken for inactive token, got %v", err)
	}
}

// --- RFC 9728 Metadata & HTTP Middleware Tests ---

func TestMiddlewareAndProtectedResourceMetadata(t *testing.T) {
	keys := newTestKeySet(t)
	jwksHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{ecJWK("ec-1", "P-256", &keys.ec256.PublicKey)},
		})
	})

	t.Setenv("CORTEX_AUTH_TOKEN", "static-backup-key")

	authCfg := &config.AuthConfig{
		Enabled: true,
		OAuth2: config.OAuth2Config{
			Enabled:        true,
			ResourceURL:    "https://cortex.example.com/mcp",
			Issuer:         "https://idp.example.com",
			JWKSURL:        "https://idp.example.com/jwks.json",
			RequiredScopes: []string{"cortex:use"},
		},
		Tokens: config.StaticTokenAuthConfig{
			Enabled: true,
			EnvVar:  "CORTEX_AUTH_TOKEN",
		},
	}

	composite, enabled, err := NewFromConfig(authCfg)
	if err != nil || !enabled {
		t.Fatalf("NewFromConfig failed: enabled=%v err=%v", enabled, err)
	}
	composite.SetHTTPClient(handlerHTTPClient(jwksHandler))

	// Test RFC 9728 Metadata Handler
	metaReq := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
	metaRec := httptest.NewRecorder()
	ProtectedResourceMetadataHandler(composite.OAuth2Config(), "/mcp").ServeHTTP(metaRec, metaReq)

	if metaRec.Code != http.StatusOK {
		t.Fatalf("metadata status = %d, want 200", metaRec.Code)
	}
	var meta ProtectedResourceMetadata
	if err := json.Unmarshal(metaRec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if meta.Resource != "https://cortex.example.com/mcp" {
		t.Errorf("metadata.resource = %q", meta.Resource)
	}
	if len(meta.AuthorizationServers) != 1 || meta.AuthorizationServers[0] != "https://idp.example.com" {
		t.Errorf("metadata.authorization_servers = %v", meta.AuthorizationServers)
	}
	if len(meta.ScopesSupported) != 1 || meta.ScopesSupported[0] != "cortex:use" {
		t.Errorf("metadata.scopes_supported = %v", meta.ScopesSupported)
	}

	// Wrap test handler with Middleware
	var gotPrincipal *Principal
	protected := Middleware(composite, "/mcp")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPrincipal, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Missing Authorization header -> 401 with resource_metadata
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", rec.Code)
	}
	wwwAuth := rec.Header().Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, `resource_metadata="https://cortex.example.com/.well-known/oauth-protected-resource/mcp"`) {
		t.Errorf("unexpected WWW-Authenticate header: %q", wwwAuth)
	}

	// 2. Valid JWT missing required scope -> 403 insufficient_scope
	lowScopeJWT := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-1"}, map[string]any{
		"iss":   "https://idp.example.com",
		"aud":   "https://cortex.example.com/mcp",
		"sub":   "user-low",
		"exp":   time.Now().Add(5 * time.Minute).Unix(),
		"scope": "profile",
	}, keys.ec256)
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+lowScopeJWT)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("low scope status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("WWW-Authenticate"), `error="insufficient_scope"`) {
		t.Errorf("expected insufficient_scope in WWW-Authenticate: %q", rec.Header().Get("WWW-Authenticate"))
	}

	// 3. Valid JWT with required scope -> 200
	goodJWT := signTestJWT(t, map[string]any{"alg": "ES256", "kid": "ec-1"}, map[string]any{
		"iss":   "https://idp.example.com",
		"aud":   "https://cortex.example.com/mcp",
		"sub":   "user-ok",
		"exp":   time.Now().Add(5 * time.Minute).Unix(),
		"scope": "cortex:use",
	}, keys.ec256)
	req = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+goodJWT)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid JWT status = %d, want 200", rec.Code)
	}
	if gotPrincipal == nil || gotPrincipal.Subject != "user-ok" {
		t.Errorf("expected principal user-ok, got %+v", gotPrincipal)
	}

	// 4. Static Bearer token also works on the same composite server -> 200
	gotPrincipal = nil
	req = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer static-backup-key")
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("static token status = %d, want 200", rec.Code)
	}
	if gotPrincipal == nil || gotPrincipal.AuthMethod != "static_token" {
		t.Errorf("expected static_token principal, got %+v", gotPrincipal)
	}
}
