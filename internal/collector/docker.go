package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type dockerCPUSample struct {
	totalUsage  uint64
	systemUsage uint64
}

type dockerCollector struct {
	sockPath string
	client   *http.Client

	mu      sync.RWMutex
	summary DockerSummary
	prevCPU map[string]dockerCPUSample
}

func newDockerCollector(sockPath string) *dockerCollector {
	if sockPath == "" {
		sockPath = "/var/run/docker.sock"
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
	}
	return &dockerCollector{
		sockPath: sockPath,
		client:   &http.Client{Transport: tr, Timeout: 4 * time.Second},
		prevCPU:  make(map[string]dockerCPUSample),
	}
}

func (d *dockerCollector) snapshot() DockerSummary {
	d.mu.RLock()
	defer d.mu.RUnlock()
	cp := d.summary
	if len(d.summary.Containers) > 0 {
		cp.Containers = make([]ContainerInfo, len(d.summary.Containers))
		copy(cp.Containers, d.summary.Containers)
	}
	return cp
}

type dockerContainerJSON struct {
	ID      string   `json:"Id"`
	Names   []string `json:"Names"`
	Image   string   `json:"Image"`
	State   string   `json:"State"`
	Status  string   `json:"Status"`
	Created int64    `json:"Created"`
	Ports   []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
}

type dockerStatsJSON struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage  uint64   `json:"total_usage"`
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     uint32 `json:"online_cpus"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	BlkioStats struct {
		IOServiceBytesRecursive []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

func (d *dockerCollector) refresh(ctx context.Context) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://docker/containers/json?all=1", nil)
	if err != nil {
		d.setErr(err)
		return
	}
	resp, err := d.client.Do(req)
	if err != nil {
		d.setErr(err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		d.setErr(fmt.Errorf("docker API status %d", resp.StatusCode))
		return
	}

	var list []dockerContainerJSON
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		d.setErr(err)
		return
	}

	results := make([]ContainerInfo, len(list))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var cpuMu sync.Mutex
	nextPrevCPU := make(map[string]dockerCPUSample, len(list))

	d.mu.RLock()
	oldPrev := make(map[string]dockerCPUSample, len(d.prevCPU))
	for k, v := range d.prevCPU {
		oldPrev[k] = v
	}
	d.mu.RUnlock()

	for i, c := range list {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		shortID := c.ID
		if len(shortID) > 12 {
			shortID = shortID[:12]
		}
		info := ContainerInfo{
			ID:      shortID,
			Name:    name,
			Image:   c.Image,
			State:   strings.ToLower(c.State),
			Status:  c.Status,
			Health:  parseDockerHealth(c.Status),
			Created: c.Created,
			Ports:   formatDockerPorts(c.Ports),
		}
		results[i] = info

		if info.State != "running" {
			continue
		}

		wg.Add(1)
		go func(idx int, fullID string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			stats, err := d.fetchStats(ctx, fullID)
			if err != nil {
				return
			}
			sample := dockerCPUSample{
				totalUsage:  stats.CPUStats.CPUUsage.TotalUsage,
				systemUsage: stats.CPUStats.SystemCPUUsage,
			}
			cpuMu.Lock()
			nextPrevCPU[fullID] = sample
			prev, hasPrev := oldPrev[fullID]
			cpuMu.Unlock()

			cpuPct := 0.0
			if hasPrev {
				cpuPct = calcDockerCPUPct(sample, prev, stats.CPUStats.OnlineCPUs, len(stats.CPUStats.CPUUsage.PercpuUsage))
			}
			memUsed, memPct := calcDockerMem(stats.MemoryStats.Usage, stats.MemoryStats.Limit, stats.MemoryStats.Stats)

			var netRx, netTx uint64
			for _, nw := range stats.Networks {
				netRx += nw.RxBytes
				netTx += nw.TxBytes
			}
			var blkR, blkW uint64
			for _, entry := range stats.BlkioStats.IOServiceBytesRecursive {
				switch strings.ToLower(entry.Op) {
				case "read":
					blkR += entry.Value
				case "write":
					blkW += entry.Value
				}
			}

			results[idx].CPUPct = round2(cpuPct)
			results[idx].MemUsedBytes = memUsed
			results[idx].MemLimitBytes = stats.MemoryStats.Limit
			results[idx].MemPct = round1(memPct)
			results[idx].NetRxBytes = netRx
			results[idx].NetTxBytes = netTx
			results[idx].BlockRead = blkR
			results[idx].BlockWrite = blkW
		}(i, c.ID)
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool {
		if results[i].State != results[j].State {
			return results[i].State == "running"
		}
		if results[i].MemUsedBytes != results[j].MemUsedBytes {
			return results[i].MemUsedBytes > results[j].MemUsedBytes
		}
		return results[i].Name < results[j].Name
	})

	sum := DockerSummary{
		Available:  true,
		Total:      len(results),
		Containers: results,
		UpdatedAt:  time.Now().Unix(),
	}
	for _, c := range results {
		if c.State == "running" {
			sum.Running++
			sum.TotalMemBytes += c.MemUsedBytes
			sum.TotalCPUPct += c.CPUPct
			if c.Health == "healthy" {
				sum.Healthy++
			} else if c.Health == "unhealthy" {
				sum.Unhealthy++
			}
		} else {
			sum.Stopped++
		}
	}
	sum.TotalCPUPct = round2(sum.TotalCPUPct)

	d.mu.Lock()
	d.summary = sum
	d.prevCPU = nextPrevCPU
	d.mu.Unlock()
}

func (d *dockerCollector) fetchStats(parent context.Context, id string) (*dockerStatsJSON, error) {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	url := fmt.Sprintf("http://docker/containers/%s/stats?stream=false&one-shot=true", id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("stats status %d", resp.StatusCode)
	}
	var st dockerStatsJSON
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (d *dockerCollector) setErr(err error) {
	d.mu.Lock()
	d.summary = DockerSummary{
		Available: false,
		Error:     err.Error(),
		UpdatedAt: time.Now().Unix(),
	}
	d.mu.Unlock()
}

func calcDockerCPUPct(curr, prev dockerCPUSample, onlineCPUs uint32, perCPULen int) float64 {
	if curr.totalUsage <= prev.totalUsage || curr.systemUsage <= prev.systemUsage {
		return 0
	}
	cpuDelta := float64(curr.totalUsage - prev.totalUsage)
	sysDelta := float64(curr.systemUsage - prev.systemUsage)
	cpus := float64(onlineCPUs)
	if cpus <= 0 {
		cpus = float64(perCPULen)
	}
	if cpus <= 0 {
		cpus = float64(runtime.NumCPU())
	}
	pct := (cpuDelta / sysDelta) * cpus * 100.0
	if pct < 0 {
		return 0
	}
	return pct
}

// calcDockerMem uses cgroup v2 inactive_file deduction with v1 cache fallback.
func calcDockerMem(usage, limit uint64, stats map[string]uint64) (used uint64, pct float64) {
	var reclaim uint64
	if stats != nil {
		if v, ok := stats["inactive_file"]; ok {
			reclaim = v
		} else if v, ok := stats["cache"]; ok {
			reclaim = v
		}
	}
	if usage > reclaim {
		used = usage - reclaim
	} else {
		used = usage
	}
	if limit > 0 {
		pct = float64(used) / float64(limit) * 100.0
		if pct > 100 {
			pct = 100
		}
	}
	return used, pct
}

func parseDockerHealth(status string) string {
	s := strings.ToLower(status)
	switch {
	case strings.Contains(s, "(healthy)"):
		return "healthy"
	case strings.Contains(s, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(s, "health: starting"):
		return "starting"
	default:
		return "none"
	}
}

func formatDockerPorts(ports []struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		var s string
		if p.PublicPort > 0 {
			s = fmt.Sprintf("%d->%d/%s", p.PublicPort, p.PrivatePort, p.Type)
		} else if p.PrivatePort > 0 {
			s = fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
		} else {
			continue
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
