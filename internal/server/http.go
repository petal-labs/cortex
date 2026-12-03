package server

import "github.com/petal-labs/cortex/v2/pkg/mcpauth"

// HTTPConfig configures Cortex's remote HTTP/SSE MCP server.
type HTTPConfig = mcpauth.RemoteConfig

// RemoteServer serves the Cortex MCP server over Streamable HTTP or SSE with
// optional OAuth 2.1 / static Bearer token authentication, RFC 9728 metadata,
// Origin/Host DNS-rebinding defense, CORS handling, TLS, and graceful shutdown.
type RemoteServer = mcpauth.RemoteServer

// NewRemoteServer constructs a RemoteServer for the specified HTTP/SSE transport.
func (s *Server) NewRemoteServer(cfg *HTTPConfig) (*RemoteServer, error) {
	return mcpauth.NewRemoteServer(s.mcp, cfg)
}
