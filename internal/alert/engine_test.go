package alert

import (
	"strings"
	"testing"
	"time"

	"server-monitor/internal/collector"
)

func baseSnapshot(ts int64) collector.Snapshot {
	return collector.Snapshot{
		Timestamp: ts,
		Host:      collector.HostInfo{Hostname: "test-host", CPUCores: 2},
		CPU:       collector.CPUMetrics{UsagePct: 10, Load1: 0.2, Load5: 0.2, Load15: 0.2},
		Memory: collector.MemoryMetrics{
			TotalBytes:     2 * 1024 * 1024 * 1024,
			UsedBytes:      1 * 1024 * 1024 * 1024,
			AvailableBytes: 1 * 1024 * 1024 * 1024,
			UsedPct:        50,
			SwapTotalBytes: 4 * 1024 * 1024 * 1024,
			SwapUsedBytes:  200 * 1024 * 1024,
			SwapUsedPct:    5,
		},
		Disk: collector.DiskMetrics{
			Mounts: []collector.DiskMount{{
				Mountpoint:  "/",
				TotalBytes:  50 * 1024 * 1024 * 1024,
				UsedBytes:   30 * 1024 * 1024 * 1024,
				AvailBytes:  20 * 1024 * 1024 * 1024,
				UsedPct:     60,
				InodesTotal: 100000,
				InodesUsed:  10000,
			}},
		},
		Docker: collector.DockerSummary{Available: true},
	}
}

func TestEngineDebounceEscalationCooldownAndRecovery(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var sentSubjects []string

	cfg := Config{
		Cooldown:    30 * time.Minute,
		RecoveryFor: 60 * time.Second,
		Thresholds:  DefaultThresholds(),
	}
	eng := NewEngine(cfg, nil)
	eng.nowFn = func() time.Time { return now }
	eng.sendEmailFn = func(subj, plain, html string) error {
		sentSubjects = append(sentSubjects, subj)
		return nil
	}

	// Warning CPU starts
	snap := baseSnapshot(now.Unix())
	snap.CPU.UsagePct = 88
	eng.Evaluate(snap)
	if len(sentSubjects) != 0 {
		t.Fatalf("should not fire before sustained duration, got %v", sentSubjects)
	}

	// Still under 60s
	now = now.Add(45 * time.Second)
	eng.Evaluate(snap)
	if len(sentSubjects) != 0 {
		t.Fatalf("should not fire at 45s, got %v", sentSubjects)
	}

	// Hits 60s -> fires WARNING
	now = now.Add(20 * time.Second)
	eng.Evaluate(snap)
	if len(sentSubjects) != 1 || !strings.Contains(sentSubjects[0], "预警") {
		t.Fatalf("expected 1 warning email, got %v", sentSubjects)
	}

	// Within cooldown -> suppressed
	now = now.Add(5 * time.Minute)
	eng.Evaluate(snap)
	if len(sentSubjects) != 1 {
		t.Fatalf("expected cooldown suppression, got %v", sentSubjects)
	}

	// Escalation warning -> critical bypasses cooldown
	snap.CPU.UsagePct = 97
	now = now.Add(1 * time.Minute)
	eng.Evaluate(snap)
	if len(sentSubjects) != 2 || !strings.Contains(sentSubjects[1], "严重告警") {
		t.Fatalf("expected escalation email, got %v", sentSubjects)
	}

	// Condition clears -> waits RecoveryFor
	snap.CPU.UsagePct = 15
	now = now.Add(1 * time.Minute)
	eng.Evaluate(snap)
	if len(sentSubjects) != 2 {
		t.Fatalf("should wait RecoveryFor before sending resolved email, got %v", sentSubjects)
	}

	now = now.Add(65 * time.Second)
	eng.Evaluate(snap)
	if len(sentSubjects) != 3 || !strings.Contains(sentSubjects[2], "已恢复") {
		t.Fatalf("expected resolved email, got %v", sentSubjects)
	}
}

func TestEngineDockerBaselineExitedIgnored(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var sent []string

	eng := NewEngine(Config{Cooldown: 30 * time.Minute, RecoveryFor: 60 * time.Second, Thresholds: DefaultThresholds()}, nil)
	eng.nowFn = func() time.Time { return now }
	eng.sendEmailFn = func(subj, plain, html string) error {
		sent = append(sent, subj)
		return nil
	}

	snap := baseSnapshot(now.Unix())
	snap.Docker.Containers = []collector.ContainerInfo{
		{Name: "old-test", State: "exited", Status: "Exited (1) 2 weeks ago"},
		{Name: "app", State: "running", Status: "Up 3 days (healthy)", Health: "healthy"},
	}

	eng.Evaluate(snap)
	now = now.Add(2 * time.Minute)
	eng.Evaluate(snap)
	if len(sent) != 0 {
		t.Fatalf("baseline exited container should not fire email, got %v", sent)
	}

	// Now running app crashes
	snap.Docker.Containers[1] = collector.ContainerInfo{Name: "app", State: "exited", Status: "Exited (137) 1 second ago"}
	eng.Evaluate(snap)
	now = now.Add(20 * time.Second)
	eng.Evaluate(snap)
	if len(sent) != 1 || !strings.Contains(sent[0], "app") {
		t.Fatalf("expected alert for newly crashed container app, got %v", sent)
	}
}

func TestPredictDiskFillHours(t *testing.T) {
	now := int64(1700000000)
	pts := []collector.HistoryPoint{
		{TS: now - 4*3600, DiskUsedPct: 80.0},
		{TS: now - 2*3600, DiskUsedPct: 82.0},
		{TS: now, DiskUsedPct: 84.0},
	}
	eta, rate, ok := predictDiskFillHours(pts, 84.0)
	if !ok {
		t.Fatalf("expected valid prediction")
	}
	if rate < 0.99 || rate > 1.01 {
		t.Fatalf("expected ~1%%/h rate, got %v", rate)
	}
	if eta < 15.9 || eta > 16.1 {
		t.Fatalf("expected ~16h ETA, got %v", eta)
	}
}

func TestMaskEmailAndRenderMIME(t *testing.T) {
	if got := maskEmail("alice@example.com"); got != "ali***@example.com" {
		t.Fatalf("unexpected mask: %q", got)
	}
	if got := maskEmail("ab@example.com"); got != "a***@example.com" {
		t.Fatalf("unexpected short mask: %q", got)
	}

	snap := baseSnapshot(1700000000)
	subj, plain, htmlBody := RenderAlertEmail("demo", "https://monitor.example.com",
		[]AlertEvent{{Key: "disk", Severity: "warning", Title: "磁盘偏高", Detail: "86%"}},
		nil, snap)
	if !strings.Contains(subj, "预警") || !strings.Contains(plain, "磁盘偏高") || !strings.Contains(htmlBody, "https://monitor.example.com") {
		t.Fatalf("rendered email missing expected content: subj=%q", subj)
	}

	raw := string(buildMIMEMessage("from@example.com", []string{"to@example.com"}, subj, plain, htmlBody))
	if !strings.Contains(raw, "MIME-Version: 1.0") || !strings.Contains(raw, "multipart/alternative") {
		t.Fatalf("invalid MIME message headers")
	}
	if !strings.Contains(raw, "Content-Transfer-Encoding: base64") {
		t.Fatalf("expected base64 Content-Transfer-Encoding")
	}
	for i, line := range strings.Split(raw, "\r\n") {
		if len(line) > 998 {
			t.Fatalf("RFC 5321 violation: line %d has %d octets (> 998)", i+1, len(line))
		}
	}
}
