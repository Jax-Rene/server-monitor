package collector

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

type Collector struct {
	host    *hostCollector
	disk    *diskCollector
	net     *networkCollector
	proc    *processCollector
	docker  *dockerCollector
	systemd *systemdCollector

	mu          sync.RWMutex
	latest      Snapshot
	subscribers map[chan Snapshot]struct{}

	onSample func(HistoryPoint, Snapshot)
}

func New(publicIP string, watchedServices []string, onSample func(HistoryPoint, Snapshot)) *Collector {
	return &Collector{
		host:        newHostCollector(publicIP),
		disk:        newDiskCollector(),
		net:         newNetworkCollector(),
		proc:        newProcessCollector(),
		docker:      newDockerCollector("/var/run/docker.sock"),
		systemd:     newSystemdCollector(watchedServices),
		subscribers: make(map[chan Snapshot]struct{}),
		onSample:    onSample,
	}
}

func (c *Collector) Start(ctx context.Context) {
	// Prime baseline counters so first pushed sample already has realistic rates
	c.collectHostPass()
	go c.docker.refresh(ctx)
	go c.systemd.refresh(ctx)

	// Host + Net + DiskIO + Process loop every 2s
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				snap := c.collectHostPass()
				c.broadcast(snap)
				if c.onSample != nil {
					c.onSample(toHistoryPoint(snap), snap)
				}
			}
		}
	}()

	// Docker loop every 5s
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.docker.refresh(ctx)
			}
		}
	}()

	// Systemd loop every 10s
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.systemd.refresh(ctx)
			}
		}
	}()

	// Disk directory breakdown async 3s after start and then every 10 minutes
	go func() {
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			c.disk.scanBreakdown(ctx)
		}
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.disk.scanBreakdown(ctx)
			}
		}
	}()
}

func (c *Collector) collectHostPass() Snapshot {
	now := time.Now()
	hostInfo, cpu, mem := c.host.collect()
	disk := c.disk.collect()
	netMetrics := c.net.collect()
	procs := c.proc.collect(mem.TotalBytes, c.host.lastTotalDelta)
	docker := c.docker.snapshot()
	services := c.systemd.snapshot()

	snap := Snapshot{
		Timestamp:   now.Unix(),
		CollectedAt: now.Format(time.RFC3339),
		Host:        hostInfo,
		CPU:         cpu,
		Memory:      mem,
		Disk:        disk,
		Network:     netMetrics,
		Processes:   procs,
		Docker:      docker,
		Services:    services,
	}
	snap.Alerts = evaluateAlerts(snap)

	c.mu.Lock()
	c.latest = snap
	c.mu.Unlock()
	return snap
}

func (c *Collector) Latest() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.latest
}

func (c *Collector) Subscribe() (<-chan Snapshot, func()) {
	ch := make(chan Snapshot, 4)
	c.mu.Lock()
	c.subscribers[ch] = struct{}{}
	c.mu.Unlock()
	return ch, func() {
		c.mu.Lock()
		if _, ok := c.subscribers[ch]; ok {
			delete(c.subscribers, ch)
			close(ch)
		}
		c.mu.Unlock()
	}
}

func (c *Collector) broadcast(snap Snapshot) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for ch := range c.subscribers {
		select {
		case ch <- snap:
		default:
			// Drop slow client frames rather than blocking the collector
		}
	}
}

func toHistoryPoint(s Snapshot) HistoryPoint {
	diskPct := 0.0
	for _, m := range s.Disk.Mounts {
		if m.Mountpoint == "/" {
			diskPct = m.UsedPct
			break
		}
	}
	return HistoryPoint{
		TS:           s.Timestamp,
		CPUPct:       s.CPU.UsagePct,
		CPUIOWait:    s.CPU.IOWaitPct,
		Load1:        s.CPU.Load1,
		MemPct:       s.Memory.UsedPct,
		SwapPct:      s.Memory.SwapUsedPct,
		NetRxBps:     s.Network.PrimaryRxBps,
		NetTxBps:     s.Network.PrimaryTxBps,
		DiskReadBps:  s.Disk.IO.ReadBytesPerSec,
		DiskWriteBps: s.Disk.IO.WriteBytesPerSec,
		DiskUsedPct:  diskPct,
	}
}

func evaluateAlerts(s Snapshot) []AlertItem {
	alerts := make([]AlertItem, 0, 4)
	ts := s.Timestamp

	// Disk usage
	for _, m := range s.Disk.Mounts {
		if m.Mountpoint == "/" {
			if m.UsedPct >= 90 {
				alerts = append(alerts, AlertItem{
					Key:       "disk_root_crit",
					Severity:  "critical",
					Title:     fmt.Sprintf("根分区磁盘空间严重不足 (%.1f%%)", m.UsedPct),
					Detail:    fmt.Sprintf("仅剩 %s 可用，建议立即清理 Docker 镜像或日志", humanBytes(m.AvailBytes)),
					Timestamp: ts,
				})
			} else if m.UsedPct >= 80 {
				alerts = append(alerts, AlertItem{
					Key:       "disk_root_warn",
					Severity:  "warning",
					Title:     fmt.Sprintf("根分区磁盘使用率偏高 (%.1f%%)", m.UsedPct),
					Detail:    fmt.Sprintf("剩余 %s 可用，可在下方「磁盘空间分布」查看占用大户", humanBytes(m.AvailBytes)),
					Timestamp: ts,
				})
			}
			break
		}
	}

	// Memory
	if s.Memory.UsedPct >= 95 {
		alerts = append(alerts, AlertItem{
			Key:       "mem_crit",
			Severity:  "critical",
			Title:     fmt.Sprintf("内存即将耗尽 (%.1f%%)", s.Memory.UsedPct),
			Detail:    fmt.Sprintf("可用内存仅 %s", humanBytes(s.Memory.AvailableBytes)),
			Timestamp: ts,
		})
	} else if s.Memory.UsedPct >= 85 {
		alerts = append(alerts, AlertItem{
			Key:       "mem_warn",
			Severity:  "warning",
			Title:     fmt.Sprintf("内存使用率偏高 (%.1f%%)", s.Memory.UsedPct),
			Detail:    fmt.Sprintf("已用 %s / %s，可用 %s", humanBytes(s.Memory.UsedBytes), humanBytes(s.Memory.TotalBytes), humanBytes(s.Memory.AvailableBytes)),
			Timestamp: ts,
		})
	}

	// Swap
	if s.Memory.SwapUsedPct >= 50 {
		alerts = append(alerts, AlertItem{
			Key:       "swap_warn",
			Severity:  "warning",
			Title:     fmt.Sprintf("Swap 占用偏高 (%.1f%%)", s.Memory.SwapUsedPct),
			Detail:    fmt.Sprintf("已使用 %s Swap 空间", humanBytes(s.Memory.SwapUsedBytes)),
			Timestamp: ts,
		})
	} else if s.Memory.SwapUsedBytes >= 1024*1024*1024 {
		alerts = append(alerts, AlertItem{
			Key:       "swap_info",
			Severity:  "info",
			Title:     fmt.Sprintf("Swap 已使用 %s (%.1f%%)", humanBytes(s.Memory.SwapUsedBytes), s.Memory.SwapUsedPct),
			Detail:    "物理内存较紧张，部分进程页已交换到磁盘",
			Timestamp: ts,
		})
	}

	// CPU
	if s.CPU.UsagePct >= 95 {
		alerts = append(alerts, AlertItem{
			Key:       "cpu_crit",
			Severity:  "critical",
			Title:     fmt.Sprintf("CPU 使用率过高 (%.1f%%)", s.CPU.UsagePct),
			Detail:    fmt.Sprintf("Load 1m/5m/15m: %.2f / %.2f / %.2f", s.CPU.Load1, s.CPU.Load5, s.CPU.Load15),
			Timestamp: ts,
		})
	} else if s.CPU.UsagePct >= 85 {
		alerts = append(alerts, AlertItem{
			Key:       "cpu_warn",
			Severity:  "warning",
			Title:     fmt.Sprintf("CPU 负载偏高 (%.1f%%)", s.CPU.UsagePct),
			Detail:    fmt.Sprintf("Load 1m/5m/15m: %.2f / %.2f / %.2f", s.CPU.Load1, s.CPU.Load5, s.CPU.Load15),
			Timestamp: ts,
		})
	}

	// Docker containers
	for _, c := range s.Docker.Containers {
		if c.Health == "unhealthy" {
			alerts = append(alerts, AlertItem{
				Key:       "docker_unhealthy_" + c.Name,
				Severity:  "critical",
				Title:     fmt.Sprintf("容器 %s 健康检查失败", c.Name),
				Detail:    c.Status,
				Timestamp: ts,
			})
		} else if c.State == "exited" && !strings.Contains(c.Status, "Exited (0)") {
			alerts = append(alerts, AlertItem{
				Key:       "docker_exit_" + c.Name,
				Severity:  "warning",
				Title:     fmt.Sprintf("容器 %s 异常退出", c.Name),
				Detail:    c.Status,
				Timestamp: ts,
			})
		}
	}

	// Systemd services
	for _, svc := range s.Services {
		if svc.ActiveState != "active" && svc.ActiveState != "" {
			alerts = append(alerts, AlertItem{
				Key:       "systemd_" + svc.Unit,
				Severity:  "critical",
				Title:     fmt.Sprintf("系统服务 %s 状态异常 (%s)", svc.Name, svc.ActiveState),
				Detail:    svc.Description,
				Timestamp: ts,
			})
		}
	}

	return alerts
}

func humanBytes(b uint64) string {
	const (
		KB = 1024.0
		MB = KB * 1024
		GB = MB * 1024
	)
	fb := float64(b)
	switch {
	case fb >= GB:
		return fmt.Sprintf("%.2f GiB", fb/GB)
	case fb >= MB:
		return fmt.Sprintf("%.1f MiB", fb/MB)
	case fb >= KB:
		return fmt.Sprintf("%.0f KiB", fb/KB)
	default:
		return fmt.Sprintf("%d B", b)
	}
}
