package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"server-monitor/internal/alert"
	"server-monitor/internal/collector"
	"server-monitor/internal/storage"
)

const Version = "1.2.0"

type Server struct {
	collector *collector.Collector
	history   *storage.HistoryStore
	alerts    *alert.Engine
	auth      *authManager
	webFS     fs.FS
	startedAt time.Time
}

func New(c *collector.Collector, h *storage.HistoryStore, a *alert.Engine, apiKey string, webFS fs.FS) *Server {
	return &Server{
		collector: c,
		history:   h,
		alerts:    a,
		auth:      newAuthManager(apiKey),
		webFS:     webFS,
		startedAt: time.Now(),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("/api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("/api/auth/logout", s.handleAuthLogout)

	mux.HandleFunc("/api/snapshot", s.requireAuth(s.handleSnapshot))
	mux.HandleFunc("/api/history", s.requireAuth(s.handleHistory))
	mux.HandleFunc("/api/stream", s.requireAuth(s.handleStream))
	mux.HandleFunc("/api/alerts/status", s.requireAuth(s.handleAlertsStatus))
	mux.HandleFunc("/api/alerts/test", s.requireAuth(s.handleAlertsTest))

	fileServer := http.FileServer(http.FS(s.webFS))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		fileServer.ServeHTTP(w, r)
	}))
	return mux
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.isAuthorized(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"version":      Version,
		"uptimeSec":    int64(time.Since(s.startedAt).Seconds()),
		"authRequired": s.auth.enabled(),
	})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authRequired":  s.auth.enabled(),
		"authenticated": s.auth.isAuthorized(r),
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.auth.enabled() {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	ip := clientIP(r)
	if s.auth.isRateLimited(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"ok":    false,
			"error": "尝试次数过多，请 5 分钟后再试",
		})
		return
	}

	candidate := strings.TrimSpace(r.Header.Get("X-API-Key"))
	if candidate == "" {
		var body struct {
			APIKey string `json:"apiKey"`
			Key    string `json:"key"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err == nil {
			if body.APIKey != "" {
				candidate = strings.TrimSpace(body.APIKey)
			} else {
				candidate = strings.TrimSpace(body.Key)
			}
		}
	}

	if !s.auth.verifyKey(candidate) {
		s.auth.recordFailure(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":    false,
			"error": "API Key 错误",
		})
		return
	}

	s.auth.resetFailures(ip)
	s.auth.setSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.auth.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.collector.Latest())
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "1h"
	}
	pts := s.history.Query(rng)
	writeJSON(w, http.StatusOK, map[string]any{
		"range":  rng,
		"points": pts,
	})
}

func (s *Server) handleAlertsStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.alerts == nil {
		writeJSON(w, http.StatusOK, alert.StatusResponse{})
		return
	}
	writeJSON(w, http.StatusOK, s.alerts.Status())
}

func (s *Server) handleAlertsTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.alerts == nil {
		writeJSON(w, http.StatusBadRequest, alert.TestResult{Error: "alert engine unavailable"})
		return
	}
	st := s.alerts.Status()
	if !st.Email.Enabled && !st.WebhookEnabled {
		writeJSON(w, http.StatusBadRequest, alert.TestResult{
			Error: "尚未配置邮件或 Webhook 告警通道，请先在服务器 /opt/server-monitor/alert.env 中填写 SMTP 参数",
		})
		return
	}
	res := s.alerts.SendTest(s.collector.Latest())
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadGateway
	}
	writeJSON(w, code, res)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.collector.Subscribe()
	defer unsub()

	// Push initial snapshot immediately
	if err := writeSSEEvent(w, "snapshot", s.collector.Latest()); err != nil {
		return
	}
	flusher.Flush()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case snap, ok := <-ch:
			if !ok {
				return
			}
			if err := writeSSEEvent(w, "snapshot", snap); err != nil {
				return
			}
			flusher.Flush()
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
