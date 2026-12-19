package collector

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type processCollector struct {
	prevTicks map[int]uint64
	users     map[string]string
	pageSize  uint64
}

func newProcessCollector() *processCollector {
	ps := os.Getpagesize()
	if ps <= 0 {
		ps = 4096
	}
	return &processCollector{
		prevTicks: make(map[int]uint64),
		users:     loadPasswdUsers(),
		pageSize:  uint64(ps),
	}
}

func (p *processCollector) collect(totalMem uint64, totalCPUDelta uint64) []ProcessInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}

	nextTicks := make(map[int]uint64, len(p.prevTicks))
	procs := make([]ProcessInfo, 0, 128)

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statData, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		name, state, ticks, rssPages, ok := parseProcPIDStat(string(statData))
		if !ok {
			continue
		}
		nextTicks[pid] = ticks

		cpuPct := 0.0
		if prev, exists := p.prevTicks[pid]; exists && totalCPUDelta > 0 && ticks >= prev {
			// Total CPU delta across all cores -> normalized 0..100%
			cpuPct = float64(ticks-prev) / float64(totalCPUDelta) * 100
			if cpuPct > 100 {
				cpuPct = 100
			}
		}

		memRSS := rssPages * p.pageSize
		memPct := 0.0
		if totalMem > 0 {
			memPct = float64(memRSS) / float64(totalMem) * 100
		}

		procs = append(procs, ProcessInfo{
			PID:    pid,
			Name:   name,
			State:  state,
			CPUPct: round1(cpuPct),
			MemRSS: memRSS,
			MemPct: round1(memPct),
		})
	}

	p.prevTicks = nextTicks

	// Select union of top 20 by CPU and top 20 by Memory
	selected := make(map[int]bool, 35)
	byCPU := make([]ProcessInfo, len(procs))
	copy(byCPU, procs)
	sort.Slice(byCPU, func(i, j int) bool {
		if byCPU[i].CPUPct != byCPU[j].CPUPct {
			return byCPU[i].CPUPct > byCPU[j].CPUPct
		}
		return byCPU[i].MemRSS > byCPU[j].MemRSS
	})
	for i := 0; i < len(byCPU) && i < 20; i++ {
		selected[byCPU[i].PID] = true
	}

	byMem := make([]ProcessInfo, len(procs))
	copy(byMem, procs)
	sort.Slice(byMem, func(i, j int) bool {
		if byMem[i].MemRSS != byMem[j].MemRSS {
			return byMem[i].MemRSS > byMem[j].MemRSS
		}
		return byMem[i].CPUPct > byMem[j].CPUPct
	})
	for i := 0; i < len(byMem) && i < 20; i++ {
		selected[byMem[i].PID] = true
	}

	result := make([]ProcessInfo, 0, len(selected))
	for _, pr := range byCPU {
		if !selected[pr.PID] {
			continue
		}
		pr.User = p.readProcUser(pr.PID)
		pr.Command = readProcCmdline(pr.PID, pr.Name)
		result = append(result, pr)
		if len(result) >= 35 {
			break
		}
	}
	return result
}

// parseProcPIDStat safely handles spaces and parentheses inside process comm names.
func parseProcPIDStat(line string) (name, state string, totalTicks uint64, rssPages uint64, ok bool) {
	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx <= open || closeIdx+2 >= len(line) {
		return "", "", 0, 0, false
	}
	name = line[open+1 : closeIdx]
	rest := strings.Fields(line[closeIdx+2:])
	// rest[0]=state(field 3), rest[11]=utime(14), rest[12]=stime(15), rest[21]=rss(24)
	if len(rest) < 22 {
		return "", "", 0, 0, false
	}
	state = rest[0]
	utime := parseU64(rest, 11)
	stime := parseU64(rest, 12)
	rssPages = parseU64(rest, 21)
	return name, state, utime + stime, rssPages, true
}

func (p *processCollector) readProcUser(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return "-"
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "Uid:") {
			fields := strings.Fields(line[4:])
			if len(fields) > 0 {
				uid := fields[0]
				if name, ok := p.users[uid]; ok {
					return name
				}
				return uid
			}
			break
		}
	}
	return "-"
}

func readProcCmdline(pid int, fallback string) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(data) == 0 {
		return fallback
	}
	b := make([]byte, 0, len(data))
	for _, ch := range data {
		if ch == 0 {
			b = append(b, ' ')
		} else {
			b = append(b, ch)
		}
	}
	cmd := strings.TrimSpace(string(b))
	if cmd == "" {
		return fallback
	}
	if len(cmd) > 160 {
		cmd = cmd[:160] + "..."
	}
	return cmd
}

func loadPasswdUsers() map[string]string {
	m := make(map[string]string)
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return m
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), ":")
		if len(parts) >= 3 {
			m[parts[2]] = parts[0]
		}
	}
	return m
}
