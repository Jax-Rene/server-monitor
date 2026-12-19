package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"server-monitor/internal/alert"
	"server-monitor/internal/collector"
	"server-monitor/internal/storage"
)

const Version = "1.1.0"

type Server struct {
	collector *collector.Collector
	history   *storage.HistoryStore
	alerts    *alert.Engine
	webFS     fs.FS
	startedAt time.Time
}

func New(c *collector.Collector, h *storage.HistoryStore, a *alert.Engine, webFS fs.FS) *Server {
	return &Server{
		collector: c,
		history:   h,
		alerts:    a,
		webFS:     webFS,
		startedAt: time.Now(),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/snapshot", s.handleSnapshot)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/stream", s.handleStream)
	mux.HandleFunc("/api/alerts/status", s.handleAlertsStatus)
	mux.HandleFunc("/api/alerts/test", s.handleAlertsTest)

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

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"version":   Version,
		"uptimeSec": int64(time.Since(s.startedAt).Seconds()),
	})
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
