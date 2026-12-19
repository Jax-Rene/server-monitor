package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"server-monitor/internal/alert"
	"server-monitor/internal/collector"
)

func TestAlertStatusAndTestEndpoints(t *testing.T) {
	col := collector.New("", nil, nil)
	eng := alert.NewEngine(alert.Config{}, nil)
	webFS := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}
	srv := New(col, nil, eng, "", webFS)
	h := srv.Handler()

	// GET /api/alerts/status
	req := httptest.NewRequest(http.MethodGet, "/api/alerts/status", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var st alert.StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if st.Email.Enabled {
		t.Fatalf("expected email disabled with empty config")
	}

	// POST /api/alerts/test without configured channel returns 400
	req2 := httptest.NewRequest(http.MethodPost, "/api/alerts/test", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when unconfigured, got %d", rec2.Code)
	}

	// GET /api/alerts/test returns 405
	req3 := httptest.NewRequest(http.MethodGet, "/api/alerts/test", nil)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /api/alerts/test, got %d", rec3.Code)
	}
}

func TestAPIKeyAuthFlowAndRateLimit(t *testing.T) {
	const testKey = "test-secret-key"
	col := collector.New("", nil, nil)
	eng := alert.NewEngine(alert.Config{}, nil)
	webFS := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}
	srv := New(col, nil, eng, testKey, webFS)
	h := srv.Handler()

	// /api/health is open and reports authRequired: true
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authRequired":true`) {
		t.Fatalf("unexpected health response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// /api/snapshot without auth returns 401 without Basic WWW-Authenticate header
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/snapshot", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("did not expect WWW-Authenticate header, got %q", rec.Header().Get("WWW-Authenticate"))
	}

	// X-API-Key header
	req := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req.Header.Set("X-API-Key", testKey)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with X-API-Key, got %d", rec.Code)
	}

	// Authorization: Bearer header
	req = httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with Bearer token, got %d", rec.Code)
	}

	// ?key= query param
	req = httptest.NewRequest(http.MethodGet, "/api/snapshot?key="+testKey, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with ?key=, got %d", rec.Code)
	}

	// Login with wrong key -> 401
	req = httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"apiKey":"wrong"}`))
	req.Header.Set("X-Real-IP", "10.0.0.1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong key, got %d", rec.Code)
	}

	// Login with correct key -> 200 + HttpOnly cookie
	req = httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"apiKey":"`+testKey+`"}`))
	req.Header.Set("X-Real-IP", "10.0.0.1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid login, got %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	var sessCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == sessionCookieName {
			sessCookie = c
			break
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly {
		t.Fatalf("expected HttpOnly %s cookie, got %+v", sessionCookieName, cookies)
	}

	// Protected endpoint works with cookie
	req = httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with session cookie, got %d", rec.Code)
	}

	// Logout clears cookie
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for logout, got %d", rec.Code)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("expected logout to expire session cookie")
	}

	// Rate limit: 10 failed logins from same IP -> 11th returns 429
	for i := 0; i < rateLimitMaxFails; i++ {
		req = httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"apiKey":"bad"}`))
		req.Header.Set("X-Real-IP", "10.0.0.99")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}
	req = httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"apiKey":"`+testKey+`"}`))
	req.Header.Set("X-Real-IP", "10.0.0.99")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after %d failures, got %d", rateLimitMaxFails, rec.Code)
	}
}
