package collector

import (
	"math"
	"testing"
)

func TestParseProcStat(t *testing.T) {
	sample := `cpu  100 20 30 800 40 5 5 0 0 0
cpu0 50 10 15 400 20 2 3 0 0 0
cpu1 50 10 15 400 20 3 2 0 0 0
intr 12345`
	total, cores := parseProcStat(sample)
	if total.total() != 1000 {
		t.Fatalf("expected total 1000, got %d", total.total())
	}
	if len(cores) != 2 {
		t.Fatalf("expected 2 cores, got %d", len(cores))
	}
	if cores[0].user != 50 || cores[1].iowait != 20 {
		t.Fatalf("unexpected core ticks: %+v", cores)
	}
}

func TestParseMemInfo(t *testing.T) {
	sample := `MemTotal:        2000000 kB
MemFree:          100000 kB
MemAvailable:     700000 kB
Buffers:           50000 kB
Cached:           500000 kB
SReclaimable:     100000 kB
SwapTotal:      10000000 kB
SwapFree:        9000000 kB`
	m := parseMemInfo(sample)
	if m.TotalBytes != 2000000*1024 {
		t.Fatalf("unexpected total: %d", m.TotalBytes)
	}
	if m.UsedBytes != 1300000*1024 {
		t.Fatalf("unexpected used: %d", m.UsedBytes)
	}
	if m.BuffCacheBytes != 650000*1024 {
		t.Fatalf("unexpected buffCache: %d", m.BuffCacheBytes)
	}
	if math.Abs(m.UsedPct-65.0) > 0.1 {
		t.Fatalf("unexpected mem pct: %v", m.UsedPct)
	}
	if math.Abs(m.SwapUsedPct-10.0) > 0.1 {
		t.Fatalf("unexpected swap pct: %v", m.SwapUsedPct)
	}
}

func TestParseNetDev(t *testing.T) {
	sample := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 1000 10 0 0 0 0 0 0 1000 10 0 0 0 0 0 0
  eth0: 500000 200 1 0 0 0 0 0 300000 150 2 0 0 0 0 0`
	res := parseNetDev(sample)
	eth, ok := res["eth0"]
	if !ok {
		t.Fatalf("missing eth0")
	}
	if eth.rxBytes != 500000 || eth.txBytes != 300000 || eth.rxErrors != 1 || eth.txErrors != 2 {
		t.Fatalf("unexpected eth0 stats: %+v", eth)
	}
}

func TestParseProcPIDStatWithParensAndSpaces(t *testing.T) {
	// Fields after ") ": state(0) ppid(1) pgrp(2) session(3) tty(4) tpgid(5) flags(6)
	// minflt(7) cminflt(8) majflt(9) cmajflt(10) utime(11) stime(12) cutime(13) cstime(14)
	// priority(15) nice(16) num_threads(17) itrealvalue(18) starttime(19) vsize(20) rss(21)
	line := `1234 (my (weird) proc) S 1 1234 1234 0 -1 0 10 0 0 0 120 30 0 0 20 0 4 0 500 100000 256`
	name, state, ticks, rss, ok := parseProcPIDStat(line)
	if !ok {
		t.Fatalf("expected ok")
	}
	if name != "my (weird) proc" {
		t.Fatalf("unexpected name: %q", name)
	}
	if state != "S" || ticks != 150 || rss != 256 {
		t.Fatalf("unexpected parsed values: state=%s ticks=%d rss=%d", state, ticks, rss)
	}
}

func TestParseDiskStatsSkipsPartitions(t *testing.T) {
	sample := ` 253       0 vda 100 0 2000 10 50 0 1000 5 0 0 0
 253       1 vda1 10 0 200 1 5 0 100 1 0 0 0
 253       2 vda2 90 0 1800 9 45 0 900 4 0 0 0
   7       0 loop0 10 0 20 0 0 0 0 0 0 0 0
 259       0 nvme0n1 10 0 200 1 5 0 100 1 0 0 0
 259       1 nvme0n1p1 10 0 200 1 5 0 100 1 0 0 0`
	res := parseDiskStats(sample)
	if len(res) != 2 {
		t.Fatalf("expected 2 whole disks (vda, nvme0n1), got %d: %+v", len(res), res)
	}
	if _, ok := res["vda"]; !ok {
		t.Fatalf("missing vda")
	}
	if _, ok := res["nvme0n1"]; !ok {
		t.Fatalf("missing nvme0n1")
	}
}

func TestCalcDockerStats(t *testing.T) {
	prev := dockerCPUSample{totalUsage: 1000, systemUsage: 10000}
	curr := dockerCPUSample{totalUsage: 1500, systemUsage: 12000}
	cpu := calcDockerCPUPct(curr, prev, 2, 0)
	// (500 / 2000) * 2 * 100 = 50%
	if math.Abs(cpu-50.0) > 0.01 {
		t.Fatalf("expected 50%% cpu, got %v", cpu)
	}

	used, pct := calcDockerMem(200*1024*1024, 1024*1024*1024, map[string]uint64{
		"inactive_file": 50 * 1024 * 1024,
	})
	if used != 150*1024*1024 {
		t.Fatalf("expected 150MiB used, got %d", used)
	}
	if math.Abs(pct-14.6484) > 0.05 {
		t.Fatalf("unexpected mem pct: %v", pct)
	}
}

func TestParseProcNetTCP(t *testing.T) {
	sample := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0050 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 100
   1: 0100007F:1234 0100007F:5678 01 00000000:00000000 00:00000000 00000000     0        0 101
   2: 0100007F:1235 0100007F:5679 06 00000000:00000000 00:00000000 00000000     0        0 102`
	st := parseProcNetTCP(sample)
	if st.Listen != 1 || st.Established != 1 || st.TimeWait != 1 || st.Total != 3 {
		t.Fatalf("unexpected tcp states: %+v", st)
	}
}

func TestSystemdCollectorUnits(t *testing.T) {
	def := newSystemdCollector(nil)
	if len(def.units) != len(defaultWatchedUnits) {
		t.Fatalf("expected %d default units, got %d", len(defaultWatchedUnits), len(def.units))
	}

	custom := newSystemdCollector([]string{"nginx", "docker.service", "nginx.service", "  "})
	want := []string{"nginx.service", "docker.service"}
	if len(custom.units) != len(want) {
		t.Fatalf("expected %v, got %v", want, custom.units)
	}
	for i := range want {
		if custom.units[i] != want[i] {
			t.Fatalf("unit[%d]: want %q, got %q", i, want[i], custom.units[i])
		}
	}
}
