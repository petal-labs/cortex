package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/server"

	"github.com/petal-labs/cortex/v2/internal/auth"
)

// HTTPConfig configures Cortex's remote HTTP/SSE MCP server.
type HTTPConfig struct {
	// Transport selects "http" (or "streamable-http") or "sse".
	Transport string

	// Addr is the TCP address to listen on (e.g., "127.0.0.1:9810" or "0.0.0.0:9810").
	Addr string

	// EndpointPath is the HTTP path for Streamable HTTP (default "/mcp").
	EndpointPath string

	// Stateless runs Streamable HTTP without server-side session state.
	Stateless bool

	// TLSCertFile and TLSKeyFile enable HTTPS when both are set.
	TLSCertFile string
	TLSKeyFile  string

	// AllowedOrigins lists browser Origin values permitted by CORS and DNS-rebinding checks.
	// When empty, browser requests with an Origin header are allowed only from loopback hosts.
	AllowedOrigins []string

	// RequestIDHeader names an optional HTTP header echoed back for request tracing.
	RequestIDHeader string

	// Authenticator protects MCP endpoints when non-nil.
	Authenticator *auth.CompositeAuthenticator
}

// RemoteServer serves the Cortex MCP server over Streamable HTTP or SSE with
// optional OAuth 2.1 / static Bearer token authentication, RFC 9728 metadata,
// Origin validation (DNS rebinding protection), and graceful shutdown.
type RemoteServer struct {
	cfg            HTTPConfig
	httpServer     *http.Server
	handler        http.Handler
	streamableSrv  *server.StreamableHTTPServer
	sseSrv         *server.SSEServer
	endpointPath   string
	transportLabel string
}

// NewRemoteServer constructs a RemoteServer for the specified HTTP/SSE transport.
func (s *Server) NewRemoteServer(cfg *HTTPConfig) (*RemoteServer, error) {
	if cfg == nil {
		return nil, fmt.Errorf("HTTPConfig is required")
	}

	transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if transport == "" || transport == "streamable-http" {
		transport = "http"
	}

	endpointPath := strings.TrimSpace(cfg.EndpointPath)
	if endpointPath == "" {
		endpointPath = "/mcp"
	}
	if !strings.HasPrefix(endpointPath, "/") {
		endpointPath = "/" + endpointPath
	}
	endpointPath = strings.TrimRight(endpointPath, "/")
	if endpointPath == "" {
		endpointPath = "/"
	}

	mux := http.NewServeMux()
	rs := &RemoteServer{
		cfg:            *cfg,
		endpointPath:   endpointPath,
		transportLabel: transport,
	}

	// Determine the canonical MCP path used in RFC 9728 metadata URLs.
	metadataEndpointPath := endpointPath
	if transport == "sse" {
		metadataEndpointPath = "/sse"
	}

	// Mount RFC 9728 Protected Resource Metadata publicly when OAuth2 is enabled.
	if cfg.Authenticator != nil && cfg.Authenticator.OAuth2Enabled() {
		metaHandler := auth.ProtectedResourceMetadataHandler(cfg.Authenticator.OAuth2Config(), metadataEndpointPath)
		mux.Handle(auth.ProtectedResourceMetadataPath, metaHandler)
		if metadataEndpointPath != "/" {
			mux.Handle(auth.ProtectedResourceMetadataPath+metadataEndpointPath, metaHandler)
		}
	}

	authWrap := auth.Middleware(cfg.Authenticator, metadataEndpointPath)

	switch transport {
	case "http":
		opts := []server.StreamableHTTPOption{
			server.WithEndpointPath(endpointPath),
			server.WithStateLess(cfg.Stateless),
			server.WithHTTPContextFunc(propagateHTTPContext),
		}
		streamable := server.NewStreamableHTTPServer(s.mcp, opts...)
		rs.streamableSrv = streamable
		mux.Handle(endpointPath, authWrap(streamable))

	case "sse":
		sseSrv := server.NewSSEServer(s.mcp,
			server.WithSSEEndpoint("/sse"),
			server.WithMessageEndpoint("/message"),
			server.WithKeepAlive(true),
			server.WithSSEContextFunc(propagateHTTPContext),
		)
		rs.sseSrv = sseSrv
		mux.Handle("/sse", authWrap(sseSrv.SSEHandler()))
		mux.Handle("/message", authWrap(sseSrv.MessageHandler()))

	default:
		return nil, fmt.Errorf("unsupported remote transport %q (supported: http, streamable-http, sse)", cfg.Transport)
	}

	handler := originAndCORSMiddleware(cfg.Addr, cfg.AllowedOrigins)(mux)
	if hdr := strings.TrimSpace(cfg.RequestIDHeader); hdr != "" {
		handler = requestIDMiddleware(hdr)(handler)
	}
	rs.handler = handler

	rs.httpServer = &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout is intentionally left 0 so long-lived SSE / Streamable HTTP streams are not cut off.
	}

	return rs, nil
}

// Handler returns the root HTTP handler (useful for embedding or httptest).
func (r *RemoteServer) Handler() http.Handler {
	return r.handler
}

// EndpointPath returns the configured MCP HTTP endpoint path (e.g., "/mcp" or "/sse").
func (r *RemoteServer) EndpointPath() string {
	if r.transportLabel == "sse" {
		return "/sse"
	}
	return r.endpointPath
}

// Start begins listening for HTTP or HTTPS traffic. It returns nil on graceful Shutdown.
func (r *RemoteServer) Start() error {
	var err error
	if r.cfg.TLSCertFile != "" && r.cfg.TLSKeyFile != "" {
		err = r.httpServer.ListenAndServeTLS(r.cfg.TLSCertFile, r.cfg.TLSKeyFile)
	} else {
		err = r.httpServer.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully drains active HTTP requests and closes MCP transport sessions.
func (r *RemoteServer) Shutdown(ctx context.Context) error {
	var errs []error
	if r.httpServer != nil {
		if err := r.httpServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	if r.streamableSrv != nil {
		if err := r.streamableSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if r.sseSrv != nil {
		if err := r.sseSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// propagateHTTPContext copies the authenticated Principal from the HTTP request
// context into the MCP handler context created by mcp-go.
func propagateHTTPContext(ctx context.Context, r *http.Request) context.Context {
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		ctx = auth.WithPrincipal(ctx, p)
	}
	return ctx
}

func requestIDMiddleware(header string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reqID := r.Header.Get(header); reqID != "" {
				w.Header().Set(header, reqID)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// originAndCORSMiddleware validates Host (when bound to loopback) and Origin headers
// to defend against DNS rebinding attacks, prevents downstream handlers from emitting
// wildcard CORS headers unless configured, and handles CORS preflight OPTIONS requests.
func originAndCORSMiddleware(boundAddr string, allowedOrigins []string) func(http.Handler) http.Handler {
	loopbackBound := isLoopbackAddr(boundAddr)
	allowedSet := make(map[string]bool, len(allowedOrigins))
	allowAny := false
	for _, o := range allowedOrigins {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if o == "*" {
			allowAny = true
			continue
		}
		allowedSet[strings.TrimRight(o, "/")] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if loopbackBound {
				reqHost := extractHostOnly(r.Host)
				if !IsLoopbackHost(reqHost) {
					http.Error(w, "forbidden: invalid Host header", http.StatusForbidden)
					return
				}
			}

			origin := strings.TrimSpace(r.Header.Get("Origin"))
			corsOrigin := ""
			if origin != "" {
				normalized := strings.TrimRight(origin, "/")
				permitted := false
				switch {
				case allowAny:
					permitted = true
				case len(allowedSet) > 0:
					permitted = allowedSet[normalized]
				default:
					permitted = isLoopbackOrigin(normalized)
				}

				if !permitted {
					http.Error(w, "origin not allowed", http.StatusForbidden)
					return
				}

				if allowAny {
					corsOrigin = "*"
					w.Header().Set("Access-Control-Allow-Origin", "*")
				} else {
					corsOrigin = origin
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Add("Vary", "Origin")
				}
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Session-Id, Last-Event-ID, MCP-Protocol-Version")
				w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, WWW-Authenticate")
			}

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}

			if !allowAny {
				gw := &corsGuardResponseWriter{
					ResponseWriter: w,
					allowedOrigin:  corsOrigin,
				}
				next.ServeHTTP(gw, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return IsLoopbackHost(u.Hostname())
}
