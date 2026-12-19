package storage

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"server-monitor/internal/collector"
)

const (
	highResCap   = 1800          // 1 hour at 2s intervals
	retentionSec = 7 * 24 * 3600 // 7 days
	maxTargetPts = 360           // cap chart points returned for long ranges
	historyFile  = "history.jsonl"
)

type HistoryStore struct {
	mu      sync.RWMutex
	dir     string
	path    string
	hiRes   []collector.HistoryPoint
	minutes []collector.HistoryPoint

	// 60s aggregation bucket
	bucket      []collector.HistoryPoint
	lastFlushed int64
}

func NewHistoryStore(dataDir string) (*HistoryStore, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	hs := &HistoryStore{
		dir:   dataDir,
		path:  filepath.Join(dataDir, historyFile),
		hiRes: make([]collector.HistoryPoint, 0, highResCap),
	}
	hs.load()
	return hs, nil
}

func (h *HistoryStore) load() {
	f, err := os.Open(h.path)
	if err != nil {
		return
	}
	defer f.Close()

	cutoff := time.Now().Unix() - retentionSec
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var pt collector.HistoryPoint
		if err := json.Unmarshal(line, &pt); err != nil {
			continue
		}
		if pt.TS < cutoff {
			continue
		}
		h.minutes = append(h.minutes, pt)
	}
}

func (h *HistoryStore) StartCompactor(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.Compact()
			}
		}
	}()
}

func (h *HistoryStore) Add(pt collector.HistoryPoint) {
	var toPersist *collector.HistoryPoint

	h.mu.Lock()
	if len(h.hiRes) >= highResCap {
		copy(h.hiRes, h.hiRes[1:])
		h.hiRes[len(h.hiRes)-1] = pt
	} else {
		h.hiRes = append(h.hiRes, pt)
	}

	h.bucket = append(h.bucket, pt)
	if h.lastFlushed == 0 {
		h.lastFlushed = pt.TS
	}
	if pt.TS-h.lastFlushed >= 60 {
		agg := averagePoints(h.bucket)
		h.bucket = h.bucket[:0]
		h.lastFlushed = pt.TS
		h.minutes = append(h.minutes, agg)
		cutoff := pt.TS - retentionSec
		trimIdx := 0
		for trimIdx < len(h.minutes) && h.minutes[trimIdx].TS < cutoff {
			trimIdx++
		}
		if trimIdx > 0 {
			h.minutes = append([]collector.HistoryPoint(nil), h.minutes[trimIdx:]...)
		}
		toPersist = &agg
	}
	h.mu.Unlock()

	if toPersist != nil {
		h.appendLine(*toPersist)
	}
}

func (h *HistoryStore) appendLine(pt collector.HistoryPoint) {
	b, err := json.Marshal(pt)
	if err != nil {
		return
	}
	b = append(b, '\n')
	f, err := os.OpenFile(h.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(b)
	_ = f.Close()
}

// Compact atomically rewrites history.jsonl keeping only points within retentionSec.
func (h *HistoryStore) Compact() {
	cutoff := time.Now().Unix() - retentionSec

	h.mu.Lock()
	trimIdx := 0
	for trimIdx < len(h.minutes) && h.minutes[trimIdx].TS < cutoff {
		trimIdx++
	}
	if trimIdx > 0 {
		h.minutes = append([]collector.HistoryPoint(nil), h.minutes[trimIdx:]...)
	}
	snapshot := make([]collector.HistoryPoint, len(h.minutes))
	copy(snapshot, h.minutes)
	h.mu.Unlock()

	tmpPath := h.path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	for _, pt := range snapshot {
		b, err := json.Marshal(pt)
		if err != nil {
			continue
		}
		_, _ = w.Write(b)
		_ = w.WriteByte('\n')
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return
	}
	_ = f.Close()
	_ = os.Rename(tmpPath, h.path)
}

func (h *HistoryStore) Query(rangeStr string) []collector.HistoryPoint {
	now := time.Now().Unix()
	var dur int64
	useHiRes := false

	switch rangeStr {
	case "15m":
		dur = 15 * 60
		useHiRes = true
	case "1h":
		dur = 60 * 60
		useHiRes = true
	case "6h":
		dur = 6 * 60 * 60
	case "24h":
		dur = 24 * 60 * 60
	case "7d":
		dur = 7 * 24 * 60 * 60
	default:
		dur = 60 * 60
		useHiRes = true
	}

	since := now - dur

	h.mu.RLock()
	defer h.mu.RUnlock()

	if useHiRes {
		// Merge older 1m points before hiRes start with 2s hiRes points
		var hiStart int64 = now + 1
		hiPts := make([]collector.HistoryPoint, 0, len(h.hiRes))
		for _, pt := range h.hiRes {
			if pt.TS >= since {
				if pt.TS < hiStart {
					hiStart = pt.TS
				}
				hiPts = append(hiPts, pt)
			}
		}
		out := make([]collector.HistoryPoint, 0, len(hiPts)+60)
		for _, pt := range h.minutes {
			if pt.TS >= since && pt.TS < hiStart {
				out = append(out, pt)
			}
		}
		out = append(out, hiPts...)
		return downsample(out, maxTargetPts)
	}

	out := make([]collector.HistoryPoint, 0, len(h.minutes))
	for _, pt := range h.minutes {
		if pt.TS >= since {
			out = append(out, pt)
		}
	}
	// Append recent hiRes points after last minute point so chart stays fresh
	var lastMinTS int64
	if len(out) > 0 {
		lastMinTS = out[len(out)-1].TS
	}
	if len(h.hiRes) > 0 {
		recent := make([]collector.HistoryPoint, 0, len(h.hiRes))
		for _, pt := range h.hiRes {
			if pt.TS > lastMinTS && pt.TS >= since {
				recent = append(recent, pt)
			}
		}
		if len(recent) > 0 {
			out = append(out, averagePoints(recent))
		}
	}
	return downsample(out, maxTargetPts)
}

func averagePoints(pts []collector.HistoryPoint) collector.HistoryPoint {
	if len(pts) == 0 {
		return collector.HistoryPoint{}
	}
	var sum collector.HistoryPoint
	for _, p := range pts {
		sum.CPUPct += p.CPUPct
		sum.CPUIOWait += p.CPUIOWait
		sum.Load1 += p.Load1
		sum.MemPct += p.MemPct
		sum.SwapPct += p.SwapPct
		sum.NetRxBps += p.NetRxBps
		sum.NetTxBps += p.NetTxBps
		sum.DiskReadBps += p.DiskReadBps
		sum.DiskWriteBps += p.DiskWriteBps
		sum.DiskUsedPct += p.DiskUsedPct
	}
	n := float64(len(pts))
	return collector.HistoryPoint{
		TS:           pts[len(pts)-1].TS,
		CPUPct:       round1(sum.CPUPct / n),
		CPUIOWait:    round1(sum.CPUIOWait / n),
		Load1:        round2(sum.Load1 / n),
		MemPct:       round1(sum.MemPct / n),
		SwapPct:      round1(sum.SwapPct / n),
		NetRxBps:     round1(sum.NetRxBps / n),
		NetTxBps:     round1(sum.NetTxBps / n),
		DiskReadBps:  round1(sum.DiskReadBps / n),
		DiskWriteBps: round1(sum.DiskWriteBps / n),
		DiskUsedPct:  round1(sum.DiskUsedPct / n),
	}
}

func downsample(pts []collector.HistoryPoint, maxPts int) []collector.HistoryPoint {
	if len(pts) <= maxPts || maxPts <= 0 {
		return pts
	}
	out := make([]collector.HistoryPoint, 0, maxPts)
	bucketSize := float64(len(pts)) / float64(maxPts)
	for i := 0; i < maxPts; i++ {
		start := int(float64(i) * bucketSize)
		end := int(float64(i+1) * bucketSize)
		if end > len(pts) {
			end = len(pts)
		}
		if start >= end {
			continue
		}
		out = append(out, averagePoints(pts[start:end]))
	}
	return out
}

func round1(v float64) float64 {
	if v < 0 {
		return 0
	}
	return float64(int64(v*10+0.5)) / 10
}

func round2(v float64) float64 {
	if v < 0 {
		return 0
	}
	return float64(int64(v*100+0.5)) / 100
}
