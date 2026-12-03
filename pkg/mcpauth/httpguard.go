package mcpauth

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// IsLoopbackHost reports whether host names a loopback address (localhost,
// 127.0.0.0/8, or ::1).
func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// IsLoopbackAddr reports whether a host or host:port listen address targets a
// loopback interface.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return IsLoopbackHost(addr)
	}
	return IsLoopbackHost(host)
}

func extractHostOnly(hostPort string) string {
	h := strings.TrimSpace(hostPort)
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	// No port present; strip IPv6 brackets if any.
	return strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
}

// isLoopbackOrigin reports whether origin is an http:// or https:// URL whose
// hostname resolves to loopback.
func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return IsLoopbackHost(u.Hostname())
}

// OriginCORSMiddleware validates Host (when boundAddr is loopback) and Origin
// headers to defend against DNS rebinding attacks (per the MCP Streamable HTTP
// specification), prevents downstream handlers from emitting wildcard
// Access-Control-Allow-Origin headers unless explicitly configured with "*",
// and handles CORS preflight OPTIONS requests.
func OriginCORSMiddleware(boundAddr string, allowedOrigins []string) func(http.Handler) http.Handler {
	loopbackBound := IsLoopbackAddr(boundAddr)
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
				gw := &CORSGuardResponseWriter{
					ResponseWriter: w,
					AllowedOrigin:  corsOrigin,
				}
				next.ServeHTTP(gw, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CORSGuardResponseWriter prevents downstream handlers (such as mcp-go's
// SSEServer) from emitting wildcard Access-Control-Allow-Origin: * headers
// while preserving http.Flusher and http.ResponseController Unwrap() support.
type CORSGuardResponseWriter struct {
	http.ResponseWriter
	AllowedOrigin string
	wroteHeader   bool
}

func (w *CORSGuardResponseWriter) sanitizeCORS() {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if w.AllowedOrigin != "" {
		w.Header().Set("Access-Control-Allow-Origin", w.AllowedOrigin)
		w.Header().Add("Vary", "Origin")
	} else {
		w.Header().Del("Access-Control-Allow-Origin")
	}
}

func (w *CORSGuardResponseWriter) WriteHeader(code int) {
	w.sanitizeCORS()
	w.ResponseWriter.WriteHeader(code)
}

func (w *CORSGuardResponseWriter) Write(p []byte) (int, error) {
	w.sanitizeCORS()
	return w.ResponseWriter.Write(p)
}

func (w *CORSGuardResponseWriter) Flush() {
	w.sanitizeCORS()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *CORSGuardResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// RequestIDMiddleware echoes a configured request-ID header from incoming
// requests onto responses for end-to-end tracing.
func RequestIDMiddleware(header string) func(http.Handler) http.Handler {
	hdr := strings.TrimSpace(header)
	return func(next http.Handler) http.Handler {
		if hdr == "" {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reqID := r.Header.Get(hdr); reqID != "" {
				w.Header().Set(hdr, reqID)
			}
			next.ServeHTTP(w, r)
		})
	}
}
