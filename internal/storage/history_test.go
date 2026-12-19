package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"server-monitor/internal/collector"
)

func TestHistoryStorePersistAndCompact(t *testing.T) {
	dir := t.TempDir()
	hs, err := NewHistoryStore(dir)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}

	now := time.Now().Unix()
	hs.Add(collector.HistoryPoint{TS: now - 120, CPUPct: 10, MemPct: 50})
	hs.Add(collector.HistoryPoint{TS: now - 60, CPUPct: 20, MemPct: 60})
	hs.Add(collector.HistoryPoint{TS: now, CPUPct: 30, MemPct: 70})

	// Ensure persistence file was created
	path := filepath.Join(dir, historyFile)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected history.jsonl to exist: %v", err)
	}

	// Reload into new store
	hs2, err := NewHistoryStore(dir)
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	pts := hs2.Query("1h")
	if len(pts) < 1 {
		t.Fatalf("expected persisted points after reload, got %d", len(pts))
	}

	// Append stale line and verify compaction drops it
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"ts":100,"cpu":99}` + "\n")
	_ = f.Close()

	hs3, err := NewHistoryStore(dir)
	if err != nil {
		t.Fatalf("reload store 3: %v", err)
	}
	hs3.Compact()
	for _, p := range hs3.Query("7d") {
		if p.TS == 100 {
			t.Fatalf("stale point should have been pruned")
		}
	}
}
