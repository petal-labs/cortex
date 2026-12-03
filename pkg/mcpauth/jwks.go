package mcpauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	maxJWKSResponseBytes = 1 << 20 // 1 MiB
	minRefreshInterval   = 10 * time.Second
)

// jwkKey holds a parsed public verification key from a JWK Set.
type jwkKey struct {
	kid string
	alg string
	kty string
	pub crypto.PublicKey
}

type jwksDocument struct {
	Keys []rawJWK `json:"keys"`
}

type rawJWK struct {
	Kty    string   `json:"kty"`
	Use    string   `json:"use"`
	KeyOps []string `json:"key_ops"`
	Alg    string   `json:"alg"`
	Kid    string   `json:"kid"`
	// RSA parameters
	N string `json:"n"`
	E string `json:"e"`
	// EC / OKP parameters
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type oidcMetadata struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
}

// jwksClient fetches, parses, and caches public keys from an OAuth2/OIDC JWKS endpoint.
type jwksClient struct {
	issuer     string
	jwksURL    string
	httpClient *http.Client
	cacheTTL   time.Duration
	now        func() time.Time

	mu              sync.RWMutex
	resolvedJWKSURL string
	keys            []jwkKey
	fetchedAt       time.Time
	lastForcedFetch time.Time
}

func newJWKSClient(issuer, jwksURL string, httpClient *http.Client, cacheTTL time.Duration) *jwksClient {
	if cacheTTL <= 0 {
		cacheTTL = 5 * time.Minute
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &jwksClient{
		issuer:          strings.TrimSpace(issuer),
		jwksURL:         strings.TrimSpace(jwksURL),
		resolvedJWKSURL: strings.TrimSpace(jwksURL),
		httpClient:      httpClient,
		cacheTTL:        cacheTTL,
		now:             time.Now,
	}
}

// KeysFor returns candidate verification keys matching kid (if non-empty) and alg.
// If no matching key is found in cache, it triggers at most one rate-limited refresh
// to pick up rotated keys.
func (c *jwksClient) KeysFor(ctx context.Context, kid, alg string) ([]jwkKey, error) {
	if err := c.ensureFresh(ctx, false); err != nil {
		return nil, err
	}

	matches := c.matchCachedKeys(kid, alg)
	if len(matches) > 0 {
		return matches, nil
	}

	// Key not found (possible key rotation). Attempt a rate-limited forced refresh.
	if err := c.ensureFresh(ctx, true); err != nil {
		return nil, err
	}
	return c.matchCachedKeys(kid, alg), nil
}

func (c *jwksClient) matchCachedKeys(kid, alg string) []jwkKey {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var matches []jwkKey
	for _, k := range c.keys {
		if kid != "" && k.kid != kid {
			continue
		}
		if k.alg != "" && alg != "" && k.alg != alg {
			continue
		}
		if !keyCompatibleWithAlg(k.pub, alg) {
			continue
		}
		matches = append(matches, k)
	}
	return matches
}

func (c *jwksClient) ensureFresh(ctx context.Context, force bool) error {
	now := c.now()

	c.mu.RLock()
	hasKeys := len(c.keys) > 0
	expired := now.Sub(c.fetchedAt) >= c.cacheTTL
	canForce := now.Sub(c.lastForcedFetch) >= minRefreshInterval
	c.mu.RUnlock()

	if hasKeys && !expired && !force {
		return nil
	}
	if force && !canForce && hasKeys && !expired {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Re-check under write lock to avoid thundering herd.
	now = c.now()
	hasKeys = len(c.keys) > 0
	expired = now.Sub(c.fetchedAt) >= c.cacheTTL
	canForce = now.Sub(c.lastForcedFetch) >= minRefreshInterval

	if hasKeys && !expired && !force {
		return nil
	}
	if force && !canForce && hasKeys && !expired {
		return nil
	}

	jwksURL := c.resolvedJWKSURL
	if jwksURL == "" {
		discovered, err := c.discoverJWKSURL(ctx)
		if err != nil {
			return err
		}
		jwksURL = discovered
		c.resolvedJWKSURL = discovered
	}

	keys, err := c.fetchJWKS(ctx, jwksURL)
	if err != nil {
		return err
	}

	c.keys = keys
	c.fetchedAt = now
	if force {
		c.lastForcedFetch = now
	}
	return nil
}

func (c *jwksClient) discoverJWKSURL(ctx context.Context) (string, error) {
	if c.issuer == "" {
		return "", fmt.Errorf("cannot discover jwks_uri: oauth2 issuer is empty")
	}

	candidates := discoveryURLs(c.issuer)
	var lastErr error
	for _, endpoint := range candidates {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Accept", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxJWKSResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("discovery %s returned HTTP %d", endpoint, resp.StatusCode)
			continue
		}

		var meta oidcMetadata
		if err := json.Unmarshal(body, &meta); err != nil {
			lastErr = fmt.Errorf("invalid discovery JSON from %s: %w", endpoint, err)
			continue
		}
		if meta.JWKSURI == "" {
			lastErr = fmt.Errorf("discovery %s missing jwks_uri", endpoint)
			continue
		}
		u, err := url.Parse(meta.JWKSURI)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			lastErr = fmt.Errorf("discovery %s returned invalid jwks_uri %q", endpoint, meta.JWKSURI)
			continue
		}
		return meta.JWKSURI, nil
	}

	return "", fmt.Errorf("failed to discover jwks_uri for issuer %q: %w", c.issuer, lastErr)
}

// discoveryURLs returns the standard OIDC Discovery 1.0 and RFC 8414 metadata URLs
// for an issuer, including RFC 8414 path-insertion when the issuer has a path component.
func discoveryURLs(issuer string) []string {
	trimmed := strings.TrimRight(issuer, "/")
	urls := []string{
		trimmed + "/.well-known/openid-configuration",
	}

	if u, err := url.Parse(trimmed); err == nil && u.Path != "" && u.Path != "/" {
		origin := u.Scheme + "://" + u.Host
		urls = append(urls,
			origin+"/.well-known/oauth-authorization-server"+u.Path,
			origin+"/.well-known/openid-configuration"+u.Path,
		)
	}
	urls = append(urls, trimmed+"/.well-known/oauth-authorization-server")
	return urls
}

func (c *jwksClient) fetchJWKS(ctx context.Context, jwksURL string) ([]jwkKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build JWKS request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch JWKS from %s: %w", jwksURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS endpoint %s returned HTTP %d", jwksURL, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read JWKS response: %w", err)
	}

	var doc jwksDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("parse JWKS JSON: %w", err)
	}

	parsed := make([]jwkKey, 0, len(doc.Keys))
	for _, raw := range doc.Keys {
		// Skip encryption-only keys or keys without verify op.
		if raw.Use != "" && raw.Use != "sig" {
			continue
		}
		if len(raw.KeyOps) > 0 && !containsString(raw.KeyOps, "verify") {
			continue
		}

		pub, err := parseRawJWK(raw)
		if err != nil {
			// Skip unsupported or malformed individual keys so one exotic key
			// in an IdP's JWK set doesn't break verification for valid keys.
			continue
		}

		parsed = append(parsed, jwkKey{
			kid: raw.Kid,
			alg: raw.Alg,
			kty: raw.Kty,
			pub: pub,
		})
	}

	if len(parsed) == 0 {
		return nil, fmt.Errorf("JWKS at %s contained no usable signing keys", jwksURL)
	}
	return parsed, nil
}

func parseRawJWK(raw rawJWK) (crypto.PublicKey, error) {
	switch raw.Kty {
	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(raw.N)
		if err != nil || len(nBytes) == 0 {
			return nil, fmt.Errorf("invalid RSA modulus")
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(raw.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 4 {
			return nil, fmt.Errorf("invalid RSA exponent")
		}
		e := 0
		for _, b := range eBytes {
			e = (e << 8) | int(b)
		}
		if e < 3 || e%2 == 0 {
			return nil, fmt.Errorf("invalid RSA exponent value")
		}
		n := new(big.Int).SetBytes(nBytes)
		if n.BitLen() < 2048 {
			return nil, fmt.Errorf("RSA key modulus too small (%d bits, minimum 2048)", n.BitLen())
		}
		return &rsa.PublicKey{N: n, E: e}, nil

	case "EC":
		var curve elliptic.Curve
		switch raw.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported EC curve %q", raw.Crv)
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(raw.X)
		if err != nil {
			return nil, fmt.Errorf("invalid EC x coordinate")
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(raw.Y)
		if err != nil {
			return nil, fmt.Errorf("invalid EC y coordinate")
		}
		coordSize := (curve.Params().BitSize + 7) / 8
		if len(xBytes) != coordSize || len(yBytes) != coordSize {
			return nil, fmt.Errorf("invalid EC coordinate length for %s", raw.Crv)
		}
		pub := &ecdsa.PublicKey{
			Curve: curve,
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}
		// ECDH validates the point lies on the curve and is not the point at infinity.
		if _, err := pub.ECDH(); err != nil {
			return nil, fmt.Errorf("EC key not on curve %s: %w", raw.Crv, err)
		}
		return pub, nil

	case "OKP":
		if raw.Crv != "Ed25519" {
			return nil, fmt.Errorf("unsupported OKP curve %q", raw.Crv)
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(raw.X)
		if err != nil || len(xBytes) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid Ed25519 public key")
		}
		return ed25519.PublicKey(xBytes), nil

	default:
		return nil, fmt.Errorf("unsupported JWK key type %q", raw.Kty)
	}
}

func keyCompatibleWithAlg(pub crypto.PublicKey, alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "PS256", "PS384", "PS512":
		_, ok := pub.(*rsa.PublicKey)
		return ok
	case "ES256":
		ec, ok := pub.(*ecdsa.PublicKey)
		return ok && ec.Curve == elliptic.P256()
	case "ES384":
		ec, ok := pub.(*ecdsa.PublicKey)
		return ok && ec.Curve == elliptic.P384()
	case "ES512":
		ec, ok := pub.(*ecdsa.PublicKey)
		return ok && ec.Curve == elliptic.P521()
	case "EdDSA":
		_, ok := pub.(ed25519.PublicKey)
		return ok
	default:
		return false
	}
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}
