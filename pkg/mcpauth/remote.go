package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	mcpserver "github.com/mark3labs/mcp-go/server"
)

// RemoteConfig configures a remote HTTP/SSE MCP server wrapped with OAuth 2.1 /
// static Bearer token authentication, RFC 9728 metadata, and Origin/CORS defense.
type RemoteConfig struct {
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
	Authenticator *CompositeAuthenticator
}

// RemoteServer serves any mark3labs/mcp-go MCPServer over Streamable HTTP or SSE
// with optional OAuth 2.1 / static Bearer token authentication, RFC 9728 metadata,
// Host/Origin DNS-rebinding protection, CORS handling, TLS, and graceful shutdown.
type RemoteServer struct {
	cfg            RemoteConfig
	httpServer     *http.Server
	handler        http.Handler
	streamableSrv  *mcpserver.StreamableHTTPServer
	sseSrv         *mcpserver.SSEServer
	endpointPath   string
	transportLabel string
}

// MountProtectedResourceMetadata registers RFC 9728 Protected Resource Metadata
// routes on mux for both the root well-known path and the endpoint-specific path.
func MountProtectedResourceMetadata(mux *http.ServeMux, cfg *OAuth2Config, endpointPath string) {
	if mux == nil || cfg == nil {
		return
	}
	cleanPath := normalizeEndpointPath(endpointPath)
	metaHandler := ProtectedResourceMetadataHandler(cfg, cleanPath)
	mux.Handle(ProtectedResourceMetadataPath, metaHandler)
	if cleanPath != "" && cleanPath != "/" {
		mux.Handle(ProtectedResourceMetadataPath+cleanPath, metaHandler)
	}
}

// NewRemoteServer wraps an MCPServer in a secured remote Streamable HTTP or SSE server.
func NewRemoteServer(mcpSrv *mcpserver.MCPServer, cfg *RemoteConfig) (*RemoteServer, error) {
	if mcpSrv == nil {
		return nil, fmt.Errorf("MCPServer is required")
	}
	if cfg == nil {
		return nil, fmt.Errorf("RemoteConfig is required")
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
		MountProtectedResourceMetadata(mux, cfg.Authenticator.OAuth2Config(), metadataEndpointPath)
	}

	authWrap := Middleware(cfg.Authenticator, metadataEndpointPath)

	switch transport {
	case "http":
		opts := []mcpserver.StreamableHTTPOption{
			mcpserver.WithEndpointPath(endpointPath),
			mcpserver.WithStateLess(cfg.Stateless),
			mcpserver.WithHTTPContextFunc(PropagateHTTPContext),
		}
		streamable := mcpserver.NewStreamableHTTPServer(mcpSrv, opts...)
		rs.streamableSrv = streamable
		mux.Handle(endpointPath, authWrap(streamable))

	case "sse":
		sseSrv := mcpserver.NewSSEServer(mcpSrv,
			mcpserver.WithSSEEndpoint("/sse"),
			mcpserver.WithMessageEndpoint("/message"),
			mcpserver.WithKeepAlive(true),
			mcpserver.WithSSEContextFunc(PropagateHTTPContext),
		)
		rs.sseSrv = sseSrv
		mux.Handle("/sse", authWrap(sseSrv.SSEHandler()))
		mux.Handle("/message", authWrap(sseSrv.MessageHandler()))

	default:
		return nil, fmt.Errorf("unsupported remote transport %q (supported: http, streamable-http, sse)", cfg.Transport)
	}

	handler := OriginCORSMiddleware(cfg.Addr, cfg.AllowedOrigins)(mux)
	if hdr := strings.TrimSpace(cfg.RequestIDHeader); hdr != "" {
		handler = RequestIDMiddleware(hdr)(handler)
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

// Handler returns the root HTTP handler (useful for embedding in an existing
// HTTP router or testing with httptest).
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
