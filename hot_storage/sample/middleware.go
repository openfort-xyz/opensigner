package main

import (
	"context"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"strings"
)

// identity is the authenticated subject of a request: a user id, and the auth
// provider that vouched for it. The same user id under another provider is a
// different subject.
type identity struct {
	userID   string
	provider string
}

type identityKey struct{}

func withIdentity(r *http.Request, id identity) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), identityKey{}, id))
}

// identityFrom returns the subject authMiddleware attached to the request. ok
// is false when the request never passed through it.
func identityFrom(r *http.Request) (identity, bool) {
	id, ok := r.Context().Value(identityKey{}).(identity)
	return id, ok && id.userID != ""
}

// contentTypeMiddleware requires exactly application/json (parsed, not
// substring-matched) on requests with a body. text/plain and an absent
// Content-Type are CORS-safelisted, so accepting them would let state-changing
// requests skip the CORS preflight.
func contentTypeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			mediaType, _, err := mime.ParseMediaType(r.Header.Get(contentTypeHeader))
			if err != nil || mediaType != contentTypeJSON {
				http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func corsMiddleware(next http.Handler) http.Handler {
	allowedOrigins := getAllowedOrigins()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if isOriginAllowed(origin, allowedOrigins) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		// Every header a client sends must be listed here, or the preflight fails
		// and the browser reports an opaque network error. The official iframe
		// client sends traceparent and the x-openfort-* tracing headers;
		// x-token-type accompanies third-party provider tokens.
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, x-auth-provider, x-request-id, x-player-token, x-cookie-field, "+
			"x-token-type, traceparent, x-openfort-user-id, x-openfort-chain-id, x-openfort-flow-name")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		// Lets the browser reuse a preflight result instead of sending an
		// OPTIONS request before every call.
		w.Header().Set("Access-Control-Max-Age", "600")
		w.Header().Set("Vary", "Origin")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func getAllowedOrigins() []string {
	originsEnv := os.Getenv("ALLOWED_ORIGINS")
	if originsEnv == "" {
		return []string{"http://localhost:7050", "http://localhost:7051"}
	}
	return strings.Split(originsEnv, ",")
}

func isOriginAllowed(origin string, allowed []string) bool {
	if origin == "" {
		return false
	}
	for _, a := range allowed {
		if strings.TrimSpace(a) == origin {
			return true
		}
	}
	return false
}

func authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userId, authProvider, err := validateAuth(r)
		if err != nil || userId == "" {
			unauthorized(w)
			return
		}
		slog.Debug("authenticated request", slog.String("userId", sanitizeLogValue(userId)))
		next.ServeHTTP(w, withIdentity(r, identity{userID: userId, provider: authProvider}))
	})
}
