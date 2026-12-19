package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "sm_session"
	sessionMaxAgeSec  = 30 * 24 * 3600
	rateLimitWindow   = 5 * time.Minute
	rateLimitMaxFails = 10
)

type failBucket struct {
	count   int
	firstAt time.Time
}

type authManager struct {
	apiKey       string
	sessionToken string

	mu    sync.Mutex
	fails map[string]*failBucket
	nowFn func() time.Time
}

func newAuthManager(apiKey string) *authManager {
	apiKey = strings.TrimSpace(apiKey)
	var token string
	if apiKey != "" {
		mac := hmac.New(sha256.New, []byte(apiKey))
		mac.Write([]byte("server-monitor-session-v1"))
		token = hex.EncodeToString(mac.Sum(nil))
	}
	return &authManager{
		apiKey:       apiKey,
		sessionToken: token,
		fails:        make(map[string]*failBucket),
		nowFn:        time.Now,
	}
}

func (a *authManager) enabled() bool {
	return a.apiKey != ""
}

func (a *authManager) verifyKey(candidate string) bool {
	if !a.enabled() || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(a.apiKey)) == 1
}

func (a *authManager) verifySession(token string) bool {
	if !a.enabled() || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(a.sessionToken)) == 1
}

func (a *authManager) isAuthorized(r *http.Request) bool {
	if !a.enabled() {
		return true
	}
	if key := extractRequestKey(r); key != "" && a.verifyKey(key) {
		return true
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && a.verifySession(c.Value) {
		return true
	}
	return false
}

func extractRequestKey(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get("X-API-Key")); k != "" {
		return k
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	q := r.URL.Query()
	if k := strings.TrimSpace(q.Get("key")); k != "" {
		return k
	}
	if k := strings.TrimSpace(q.Get("api_key")); k != "" {
		return k
	}
	return ""
}

func (a *authManager) setSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    a.sessionToken,
		Path:     "/",
		MaxAge:   sessionMaxAgeSec,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func (a *authManager) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (a *authManager) isRateLimited(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, ok := a.fails[ip]
	if !ok {
		return false
	}
	if a.nowFn().Sub(b.firstAt) >= rateLimitWindow {
		delete(a.fails, ip)
		return false
	}
	return b.count >= rateLimitMaxFails
}

func (a *authManager) recordFailure(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.nowFn()
	b, ok := a.fails[ip]
	if !ok || now.Sub(b.firstAt) >= rateLimitWindow {
		a.fails[ip] = &failBucket{count: 1, firstAt: now}
		return
	}
	b.count++
}

func (a *authManager) resetFailures(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.fails, ip)
}

func clientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx >= 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
