package collector

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type cpuTicks struct {
	user, nice, system, idle, iowait, irq, softirq, steal uint64
}

func (t cpuTicks) total() uint64 {
	return t.user + t.nice + t.system + t.idle + t.iowait + t.irq + t.softirq + t.steal
}

func (t cpuTicks) active() uint64 {
	return t.total() - t.idle - t.iowait
}

type hostCollector struct {
	staticInfo     HostInfo
	prevTotal      cpuTicks
	prevCores      []cpuTicks
	hasPrev        bool
	lastTotalDelta uint64
}

func newHostCollector(publicIP string) *hostCollector {
	hc := &hostCollector{
		staticInfo: HostInfo{
			Hostname: readHostname(),
			OS:       readOSRelease(),
			Kernel:   readKernel(),
			Arch:     runtime.GOARCH,
			CPUModel: readCPUModel(),
			CPUCores: runtime.NumCPU(),
			PublicIP: publicIP,
		},
	}
	return hc
}

func (h *hostCollector) collect() (HostInfo, CPUMetrics, MemoryMetrics) {
	info := h.staticInfo
	up := readUptime()
	info.UptimeSec = up
	if up > 0 {
		info.BootTime = time.Now().Unix() - int64(up)
	}

	cpu := h.collectCPU()
	mem := collectMemory()
	return info, cpu, mem
}

func (h *hostCollector) collectCPU() CPUMetrics {
	var m CPUMetrics
	data, err := os.ReadFile("/proc/stat")
	if err == nil {
		total, cores := parseProcStat(string(data))
		if len(cores) > 0 && h.staticInfo.CPUCores != len(cores) {
			h.staticInfo.CPUCores = len(cores)
		}
		if h.hasPrev {
			totDelta := total.total() - h.prevTotal.total()
			h.lastTotalDelta = totDelta
			if totDelta > 0 {
				userDelta := (total.user - h.prevTotal.user) + (total.nice - h.prevTotal.nice)
				sysDelta := (total.system - h.prevTotal.system) + (total.irq - h.prevTotal.irq) + (total.softirq - h.prevTotal.softirq)
				ioDelta := total.iowait - h.prevTotal.iowait
				stealDelta := total.steal - h.prevTotal.steal
				idleDelta := total.idle - h.prevTotal.idle

				m.UserPct = round1(float64(userDelta) / float64(totDelta) * 100)
				m.SysPct = round1(float64(sysDelta) / float64(totDelta) * 100)
				m.IOWaitPct = round1(float64(ioDelta) / float64(totDelta) * 100)
				m.StealPct = round1(float64(stealDelta) / float64(totDelta) * 100)
				m.IdlePct = round1(float64(idleDelta) / float64(totDelta) * 100)
				m.UsagePct = round1(float64(totDelta-idleDelta-ioDelta) / float64(totDelta) * 100)
				if m.UsagePct > 100 {
					m.UsagePct = 100
				}
			}
			m.PerCorePct = make([]float64, 0, len(cores))
			for i, c := range cores {
				if i < len(h.prevCores) {
					d := c.total() - h.prevCores[i].total()
					if d > 0 {
						a := c.active() - h.prevCores[i].active()
						pct := float64(a) / float64(d) * 100
						if pct > 100 {
							pct = 100
						}
						m.PerCorePct = append(m.PerCorePct, round1(pct))
					} else {
						m.PerCorePct = append(m.PerCorePct, 0)
					}
				} else {
					m.PerCorePct = append(m.PerCorePct, 0)
				}
			}
		} else {
			m.PerCorePct = make([]float64, len(cores))
		}
		h.prevTotal = total
		h.prevCores = cores
		h.hasPrev = true
	}

	if loadData, err := os.ReadFile("/proc/loadavg"); err == nil {
		l1, l5, l15, pr, pt := parseLoadAvg(string(loadData))
		m.Load1 = round2(l1)
		m.Load5 = round2(l5)
		m.Load15 = round2(l15)
		m.ProcRun = pr
		m.ProcTotal = pt
	}
	return m
}

func parseProcStat(content string) (cpuTicks, []cpuTicks) {
	var total cpuTicks
	var cores []cpuTicks
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		t := cpuTicks{
			user:    parseU64(fields, 1),
			nice:    parseU64(fields, 2),
			system:  parseU64(fields, 3),
			idle:    parseU64(fields, 4),
			iowait:  parseU64(fields, 5),
			irq:     parseU64(fields, 6),
			softirq: parseU64(fields, 7),
			steal:   parseU64(fields, 8),
		}
		if fields[0] == "cpu" {
			total = t
		} else {
			cores = append(cores, t)
		}
	}
	return total, cores
}

func parseLoadAvg(content string) (l1, l5, l15 float64, procRun, procTotal int) {
	fields := strings.Fields(content)
	if len(fields) < 4 {
		return
	}
	l1, _ = strconv.ParseFloat(fields[0], 64)
	l5, _ = strconv.ParseFloat(fields[1], 64)
	l15, _ = strconv.ParseFloat(fields[2], 64)
	parts := strings.Split(fields[3], "/")
	if len(parts) == 2 {
		procRun, _ = strconv.Atoi(parts[0])
		procTotal, _ = strconv.Atoi(parts[1])
	}
	return
}

func collectMemory() MemoryMetrics {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return MemoryMetrics{}
	}
	return parseMemInfo(string(data))
}

func parseMemInfo(content string) MemoryMetrics {
	vals := make(map[string]uint64, 16)
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		key := line[:idx]
		fields := strings.Fields(line[idx+1:])
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		// /proc/meminfo reports values in KiB
		vals[key] = v * 1024
	}

	var m MemoryMetrics
	m.TotalBytes = vals["MemTotal"]
	m.FreeBytes = vals["MemFree"]
	m.AvailableBytes = vals["MemAvailable"]
	m.BuffCacheBytes = vals["Buffers"] + vals["Cached"] + vals["SReclaimable"]
	if m.TotalBytes >= m.AvailableBytes {
		m.UsedBytes = m.TotalBytes - m.AvailableBytes
	}
	if m.TotalBytes > 0 {
		m.UsedPct = round1(float64(m.UsedBytes) / float64(m.TotalBytes) * 100)
	}

	m.SwapTotalBytes = vals["SwapTotal"]
	m.SwapFreeBytes = vals["SwapFree"]
	if m.SwapTotalBytes >= m.SwapFreeBytes {
		m.SwapUsedBytes = m.SwapTotalBytes - m.SwapFreeBytes
	}
	if m.SwapTotalBytes > 0 {
		m.SwapUsedPct = round1(float64(m.SwapUsedBytes) / float64(m.SwapTotalBytes) * 100)
	}
	return m
}

func parseU64(fields []string, idx int) uint64 {
	if idx >= len(fields) {
		return 0
	}
	v, _ := strconv.ParseUint(fields[idx], 10, 64)
	return v
}

func readHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

func readOSRelease() string {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			v := strings.TrimPrefix(line, "PRETTY_NAME=")
			return strings.Trim(v, `"`)
		}
	}
	return runtime.GOOS
}

func readKernel() string {
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return "-"
	}
	fields := strings.Fields(string(data))
	if len(fields) >= 3 {
		return fields[2]
	}
	return "-"
}

func readUptime() uint64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	f, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return uint64(f)
}

func readCPUModel() string {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return runtime.GOARCH
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "model name") {
			if idx := strings.IndexByte(line, ':'); idx >= 0 {
				return strings.TrimSpace(line[idx+1:])
			}
		}
	}
	return runtime.GOARCH
}
