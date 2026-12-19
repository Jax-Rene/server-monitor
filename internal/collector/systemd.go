package collector

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type systemdCollector struct {
	mu       sync.RWMutex
	services []ServiceInfo
	units    []string
}

var defaultWatchedUnits = []string{
	"caddy.service",
	"docker.service",
	"tailscaled.service",
	"ssh.service",
	"server-monitor.service",
}

func newSystemdCollector(watchedUnits []string) *systemdCollector {
	units := normalizeUnits(watchedUnits)
	if len(units) == 0 {
		units = make([]string, len(defaultWatchedUnits))
		copy(units, defaultWatchedUnits)
	}
	return &systemdCollector{units: units}
}

func normalizeUnits(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, u := range raw {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if !strings.HasSuffix(u, ".service") {
			u += ".service"
		}
		if seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

func (s *systemdCollector) snapshot() []ServiceInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ServiceInfo, len(s.services))
	copy(out, s.services)
	return out
}

func (s *systemdCollector) refresh(ctx context.Context) {
	units := s.discoverUnits(ctx)
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	args := append([]string{
		"show",
		"--property=Id,LoadState,ActiveState,SubState,MemoryCurrent,ActiveEnterTimestamp,Description",
	}, units...)
	cmd := exec.CommandContext(reqCtx, "systemctl", args...)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return
	}

	nowSec := time.Now().Unix()
	services := parseSystemctlShow(string(out), nowSec)

	s.mu.Lock()
	s.services = services
	s.mu.Unlock()
}

func (s *systemdCollector) discoverUnits(ctx context.Context) []string {
	out := make([]string, len(s.units))
	copy(out, s.units)
	seen := make(map[string]bool, len(out))
	for _, u := range out {
		seen[u] = true
	}

	// Detect any syncthing@*.service dynamically if unit name differs
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(reqCtx, "systemctl", "list-units", "--type=service", "--no-legend", "--plain", "syncthing*")
	data, err := cmd.Output()
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && strings.HasSuffix(fields[0], ".service") && !seen[fields[0]] {
				seen[fields[0]] = true
				out = append(out, fields[0])
			}
		}
	}
	return out
}

func parseSystemctlShow(output string, nowSec int64) []ServiceInfo {
	blocks := strings.Split(strings.TrimSpace(output), "\n\n")
	results := make([]ServiceInfo, 0, len(blocks))
	for _, blk := range blocks {
		props := make(map[string]string)
		for _, line := range strings.Split(blk, "\n") {
			eq := strings.IndexByte(line, '=')
			if eq < 0 {
				continue
			}
			props[line[:eq]] = strings.TrimSpace(line[eq+1:])
		}
		if props["LoadState"] == "" || props["LoadState"] == "not-found" {
			continue
		}
		unit := props["Id"]
		name := strings.TrimSuffix(unit, ".service")
		var memBytes uint64
		if v := props["MemoryCurrent"]; v != "" && v != "[not set]" && v != "infinity" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n < (1<<50) {
				memBytes = n
			}
		}
		var uptimeSec uint64
		if ts := props["ActiveEnterTimestamp"]; ts != "" && props["ActiveState"] == "active" {
			// Example: "Sat 2026-12-19 11:28:10 CST"
			if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", ts); err == nil && nowSec > t.Unix() {
				uptimeSec = uint64(nowSec - t.Unix())
			}
		}
		results = append(results, ServiceInfo{
			Unit:        unit,
			Name:        name,
			Description: props["Description"],
			ActiveState: props["ActiveState"],
			SubState:    props["SubState"],
			MemoryBytes: memBytes,
			UptimeSec:   uptimeSec,
		})
	}
	return results
}
