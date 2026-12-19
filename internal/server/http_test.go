package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"server-monitor/internal/alert"
	"server-monitor/internal/collector"
)

func TestAlertStatusAndTestEndpoints(t *testing.T) {
	col := collector.New("", nil, nil)
	eng := alert.NewEngine(alert.Config{}, nil)
	webFS := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}
	srv := New(col, nil, eng, webFS)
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
