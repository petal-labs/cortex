package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/petal-labs/cortex/v2/internal/config"
)

var defaultAllowedAlgorithms = []string{
	"RS256", "RS384", "RS512",
	"PS256", "PS384", "PS512",
	"ES256", "ES384", "ES512",
	"EdDSA",
}

const (
	maxIntrospectionResponseBytes = 256 << 10 // 256 KiB
	maxIntrospectionCacheEntries  = 1024
)

type jwtHeader struct {
	Alg  string   `json:"alg"`
	Typ  string   `json:"typ"`
	Kid  string   `json:"kid"`
	Crit []string `json:"crit"`
}

type introspectionCacheEntry struct {
	principal *Principal
	expiresAt time.Time
}

// OAuth2Authenticator validates OAuth 2.1 Bearer access tokens as an MCP Resource Server.
// Supports asymmetric JWT verification via JWKS (with OIDC/RFC 8414 discovery) and optional
// RFC 7662 Token Introspection for opaque tokens.
type OAuth2Authenticator struct {
	cfg           config.OAuth2Config
	expectedAud   string
	allowedAlgs   map[string]bool
	jwks          *jwksClient
	httpClient    *http.Client
	clockSkew     time.Duration
	now           func() time.Time
	clientID      string
	clientSecret  string
	cacheMu       sync.RWMutex
	introspectMap map[[sha256.Size]byte]introspectionCacheEntry
}

// NewOAuth2Authenticator creates an OAuth 2.1 Resource Server token verifier.
func NewOAuth2Authenticator(cfg *config.OAuth2Config) (*OAuth2Authenticator, error) {
	if cfg == nil || !cfg.Enabled {
		return nil, nil
	}

	httpTimeout := cfg.HTTPTimeout
	if httpTimeout <= 0 {
		httpTimeout = 10 * time.Second
	}
	httpClient := &http.Client{Timeout: httpTimeout}

	algs := cfg.AllowedAlgorithms
	if len(algs) == 0 {
		algs = defaultAllowedAlgorithms
	}
	allowedAlgs := make(map[string]bool, len(algs))
	for _, alg := range algs {
		if !isSupportedAsymmetricAlg(alg) {
			return nil, fmt.Errorf("unsupported oauth2 algorithm %q", alg)
		}
		allowedAlgs[alg] = true
	}

	expectedAud := strings.TrimSpace(cfg.Audience)
	if expectedAud == "" {
		expectedAud = strings.TrimSpace(cfg.ResourceURL)
	}

	var jwks *jwksClient
	if strings.TrimSpace(cfg.JWKSURL) != "" || strings.TrimSpace(cfg.Issuer) != "" {
		jwks = newJWKSClient(cfg.Issuer, cfg.JWKSURL, httpClient, cfg.JWKSCacheTTL)
	}

	var clientID, clientSecret string
	if cfg.Introspection.Enabled {
		if idEnv := strings.TrimSpace(cfg.Introspection.ClientIDEnv); idEnv != "" {
			clientID = os.Getenv(idEnv)
		}
		if secretEnv := strings.TrimSpace(cfg.Introspection.ClientSecretEnv); secretEnv != "" {
			clientSecret = os.Getenv(secretEnv)
		}
	}

	if jwks == nil && !cfg.Introspection.Enabled {
		return nil, fmt.Errorf("oauth2 authenticator requires issuer, jwks_url, or introspection.enabled")
	}

	clockSkew := cfg.ClockSkew
	if clockSkew == 0 {
		clockSkew = 30 * time.Second
	}

	return &OAuth2Authenticator{
		cfg:           *cfg,
		expectedAud:   expectedAud,
		allowedAlgs:   allowedAlgs,
		jwks:          jwks,
		httpClient:    httpClient,
		clockSkew:     clockSkew,
		now:           time.Now,
		clientID:      clientID,
		clientSecret:  clientSecret,
		introspectMap: make(map[[sha256.Size]byte]introspectionCacheEntry),
	}, nil
}

// SetHTTPClient overrides the HTTP client used for JWKS, discovery, and introspection requests.
func (a *OAuth2Authenticator) SetHTTPClient(client *http.Client) {
	if client == nil {
		return
	}
	a.httpClient = client
	if a.jwks != nil {
		a.jwks.mu.Lock()
		a.jwks.httpClient = client
		a.jwks.mu.Unlock()
	}
}

// Authenticate validates a Bearer token using JWT/JWKS verification and/or RFC 7662 introspection.
func (a *OAuth2Authenticator) Authenticate(ctx context.Context, token string) (*Principal, error) {
	if token == "" {
		return nil, ErrInvalidToken
	}

	isJWT := strings.Count(token, ".") == 2
	if isJWT && a.jwks != nil {
		return a.verifyJWT(ctx, token)
	}

	if a.cfg.Introspection.Enabled {
		return a.introspectToken(ctx, token)
	}

	return nil, fmt.Errorf("%w: token is not a JWT and introspection is disabled", ErrInvalidToken)
}

func (a *OAuth2Authenticator) verifyJWT(ctx context.Context, token string) (*Principal, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: malformed JWT", ErrInvalidToken)
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid JWT header encoding", ErrInvalidToken)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return nil, fmt.Errorf("%w: invalid JWT header JSON", ErrInvalidToken)
	}

	// RFC 7515 §4.1.11: reject any critical header extensions we do not understand.
	if len(hdr.Crit) > 0 {
		return nil, fmt.Errorf("%w: unsupported critical JWT header parameters", ErrInvalidToken)
	}
	if !a.allowedAlgs[hdr.Alg] {
		return nil, fmt.Errorf("%w: disallowed signing algorithm %q", ErrInvalidToken, hdr.Alg)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid JWT payload encoding", ErrInvalidToken)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) == 0 {
		return nil, fmt.Errorf("%w: invalid JWT signature encoding", ErrInvalidToken)
	}

	keys, err := a.jwks.KeysFor(ctx, hdr.Kid, hdr.Alg)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to fetch verification keys: %v", ErrInvalidToken, err)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no matching verification key found", ErrInvalidToken)
	}

	signingInput := []byte(parts[0] + "." + parts[1])
	verified := false
	for _, k := range keys {
		if verifySignature(k.pub, hdr.Alg, signingInput, sigBytes) == nil {
			verified = true
			break
		}
	}
	if !verified {
		return nil, fmt.Errorf("%w: signature verification failed", ErrInvalidToken)
	}

	claims, err := decodeClaimsMap(payloadBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid JWT payload JSON", ErrInvalidToken)
	}

	return a.validateClaims(claims, "oauth2", true)
}

func (a *OAuth2Authenticator) introspectToken(ctx context.Context, token string) (*Principal, error) {
	tokenHash := sha256.Sum256([]byte(token))

	if a.cfg.Introspection.CacheTTL > 0 {
		a.cacheMu.RLock()
		entry, ok := a.introspectMap[tokenHash]
		a.cacheMu.RUnlock()
		if ok && a.now().Before(entry.expiresAt) {
			return entry.principal, nil
		}
	}

	form := url.Values{}
	form.Set("token", token)
	form.Set("token_type_hint", "access_token")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Introspection.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: build introspection request: %v", ErrInvalidToken, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if a.clientID != "" {
		req.SetBasicAuth(a.clientID, a.clientSecret)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: introspection request failed: %v", ErrInvalidToken, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: introspection endpoint returned HTTP %d", ErrInvalidToken, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxIntrospectionResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: read introspection response: %v", ErrInvalidToken, err)
	}

	claims, err := decodeClaimsMap(body)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid introspection JSON", ErrInvalidToken)
	}

	active, _ := claims["active"].(bool)
	if !active {
		return nil, fmt.Errorf("%w: token is not active", ErrInvalidToken)
	}

	principal, err := a.validateClaims(claims, "introspection", false)
	if err != nil {
		return nil, err
	}

	if a.cfg.Introspection.CacheTTL > 0 {
		cacheUntil := a.now().Add(a.cfg.Introspection.CacheTTL)
		if exp, ok := claimInt64(claims, "exp"); ok {
			expTime := time.Unix(exp, 0)
			if expTime.Before(cacheUntil) {
				cacheUntil = expTime
			}
		}
		if cacheUntil.After(a.now()) {
			a.cacheMu.Lock()
			if len(a.introspectMap) >= maxIntrospectionCacheEntries {
				clear(a.introspectMap)
			}
			a.introspectMap[tokenHash] = introspectionCacheEntry{
				principal: principal,
				expiresAt: cacheUntil,
			}
			a.cacheMu.Unlock()
		}
	}

	return principal, nil
}

func (a *OAuth2Authenticator) validateClaims(claims map[string]any, authMethod string, requireExp bool) (*Principal, error) {
	now := a.now()

	// Validate exp
	exp, hasExp := claimInt64(claims, "exp")
	if requireExp && !hasExp {
		return nil, fmt.Errorf("%w: token missing exp claim", ErrInvalidToken)
	}
	if hasExp {
		if now.After(time.Unix(exp, 0).Add(a.clockSkew)) {
			return nil, fmt.Errorf("%w: token expired", ErrInvalidToken)
		}
	}

	// Validate nbf if present
	if nbf, hasNbf := claimInt64(claims, "nbf"); hasNbf {
		if now.Add(a.clockSkew).Before(time.Unix(nbf, 0)) {
			return nil, fmt.Errorf("%w: token not yet valid", ErrInvalidToken)
		}
	}

	// Validate iss if configured
	iss, _ := claims["iss"].(string)
	if a.cfg.Issuer != "" && iss != a.cfg.Issuer {
		return nil, fmt.Errorf("%w: issuer mismatch", ErrInvalidToken)
	}

	// Validate aud if configured (or defaulted from resource_url)
	if a.expectedAud != "" && !claimMatchesAudience(claims["aud"], a.expectedAud) {
		return nil, fmt.Errorf("%w: audience mismatch", ErrInvalidToken)
	}

	scopes := extractScopes(claims)
	if len(a.cfg.RequiredScopes) > 0 {
		var missing []string
		for _, reqScope := range a.cfg.RequiredScopes {
			if !containsString(scopes, reqScope) {
				missing = append(missing, reqScope)
			}
		}
		if len(missing) > 0 {
			return nil, &InsufficientScopeError{
				RequiredScopes: a.cfg.RequiredScopes,
				Description:    fmt.Sprintf("token missing required scopes: %s", strings.Join(missing, " ")),
			}
		}
	}

	namespaces, nsScoped := a.extractNamespaces(claims, scopes)
	if a.cfg.RequireNamespaceScope {
		nsScoped = true
		if len(namespaces) == 0 {
			return nil, &InsufficientScopeError{
				Description: "token missing required namespace authorization",
			}
		}
	}

	sub, _ := claims["sub"].(string)
	if sub == "" {
		sub, _ = claims["client_id"].(string)
	}

	return &Principal{
		Subject:           sub,
		AuthMethod:        authMethod,
		Issuer:            iss,
		Scopes:            scopes,
		NamespaceScoped:   nsScoped,
		AllowedNamespaces: namespaces,
		Claims:            claims,
	}, nil
}

func (a *OAuth2Authenticator) extractNamespaces(claims map[string]any, scopes []string) ([]string, bool) {
	seen := make(map[string]bool)
	var out []string
	scoped := false

	add := func(ns string) {
		ns = strings.TrimSpace(ns)
		if ns == "" || seen[ns] {
			return
		}
		seen[ns] = true
		out = append(out, ns)
	}

	if claimName := strings.TrimSpace(a.cfg.NamespaceClaim); claimName != "" {
		if raw, exists := claims[claimName]; exists {
			scoped = true
			switch v := raw.(type) {
			case string:
				add(v)
			case []any:
				for _, item := range v {
					if s, ok := item.(string); ok {
						add(s)
					}
				}
			}
		}
	}

	if prefix := a.cfg.NamespaceScopePrefix; prefix != "" {
		for _, s := range scopes {
			if strings.HasPrefix(s, prefix) {
				ns := strings.TrimPrefix(s, prefix)
				if ns != "" {
					scoped = true
					add(ns)
				}
			}
		}
	}

	return out, scoped
}

func decodeClaimsMap(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var claims map[string]any
	if err := dec.Decode(&claims); err != nil {
		return nil, err
	}
	if claims == nil {
		return nil, fmt.Errorf("empty claims object")
	}
	return claims, nil
}

func claimInt64(claims map[string]any, key string) (int64, bool) {
	raw, ok := claims[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, true
		}
		if f, err := v.Float64(); err == nil {
			return int64(f), true
		}
	case float64:
		return int64(v), true
	case int64:
		return v, true
	}
	return 0, false
}

func claimMatchesAudience(audClaim any, expected string) bool {
	switch v := audClaim.(type) {
	case string:
		return v == expected
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == expected {
				return true
			}
		}
	}
	return false
}

func extractScopes(claims map[string]any) []string {
	seen := make(map[string]bool)
	var scopes []string
	add := func(s string) {
		for _, part := range strings.Fields(s) {
			if !seen[part] {
				seen[part] = true
				scopes = append(scopes, part)
			}
		}
	}

	if raw, ok := claims["scope"].(string); ok {
		add(raw)
	}
	switch scp := claims["scp"].(type) {
	case string:
		add(scp)
	case []any:
		for _, item := range scp {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	}

	return scopes
}

func isSupportedAsymmetricAlg(alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512",
		"PS256", "PS384", "PS512",
		"ES256", "ES384", "ES512",
		"EdDSA":
		return true
	default:
		return false
	}
}

func verifySignature(pub crypto.PublicKey, alg string, signingInput, sig []byte) error {
	switch alg {
	case "RS256", "RS384", "RS512":
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("expected RSA public key")
		}
		h, digest := hashForAlg(alg, signingInput)
		return rsa.VerifyPKCS1v15(rsaPub, h, digest, sig)

	case "PS256", "PS384", "PS512":
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("expected RSA public key")
		}
		h, digest := hashForAlg(alg, signingInput)
		return rsa.VerifyPSS(rsaPub, h, digest, sig, &rsa.PSSOptions{
			SaltLength: rsa.PSSSaltLengthEqualsHash,
			Hash:       h,
		})

	case "ES256", "ES384", "ES512":
		ecPub, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("expected ECDSA public key")
		}
		keySize := ecKeySizeForAlg(alg)
		if len(sig) != 2*keySize {
			return fmt.Errorf("invalid ECDSA signature length %d", len(sig))
		}
		_, digest := hashForAlg(alg, signingInput)
		r := new(big.Int).SetBytes(sig[:keySize])
		s := new(big.Int).SetBytes(sig[keySize:])
		if !ecdsa.Verify(ecPub, digest, r, s) {
			return fmt.Errorf("invalid ECDSA signature")
		}
		return nil

	case "EdDSA":
		edPub, ok := pub.(ed25519.PublicKey)
		if !ok {
			return fmt.Errorf("expected Ed25519 public key")
		}
		if !ed25519.Verify(edPub, signingInput, sig) {
			return fmt.Errorf("invalid Ed25519 signature")
		}
		return nil

	default:
		return fmt.Errorf("unsupported algorithm %q", alg)
	}
}

func hashForAlg(alg string, data []byte) (crypto.Hash, []byte) {
	switch alg {
	case "RS256", "PS256", "ES256":
		sum := sha256.Sum256(data)
		return crypto.SHA256, sum[:]
	case "RS384", "PS384", "ES384":
		sum := sha512.Sum384(data)
		return crypto.SHA384, sum[:]
	case "RS512", "PS512", "ES512":
		sum := sha512.Sum512(data)
		return crypto.SHA512, sum[:]
	default:
		panic("unsupported hash algorithm: " + alg)
	}
}

func ecKeySizeForAlg(alg string) int {
	switch alg {
	case "ES256":
		return 32
	case "ES384":
		return 48
	case "ES512":
		return 66
	default:
		return 0
	}
}
