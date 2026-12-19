package collector

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type diskStatRaw struct {
	reads, readSectors, writes, writeSectors uint64
}

type diskCollector struct {
	prevStats map[string]diskStatRaw
	prevTime  time.Time

	mu          sync.RWMutex
	breakdown   []DiskDirUsage
	breakdownAt int64
	scanning    bool
}

func newDiskCollector() *diskCollector {
	return &diskCollector{
		prevStats: make(map[string]diskStatRaw),
	}
}

var allowedFSTypes = map[string]bool{
	"ext4":  true,
	"ext3":  true,
	"ext2":  true,
	"xfs":   true,
	"btrfs": true,
	"zfs":   true,
	"vfat":  true,
}

func (d *diskCollector) collect() DiskMetrics {
	now := time.Now()
	mounts := collectMounts()
	ioSummary, devices := d.collectIO(now)

	d.mu.RLock()
	bd := make([]DiskDirUsage, len(d.breakdown))
	copy(bd, d.breakdown)
	bdAt := d.breakdownAt
	scanning := d.scanning
	d.mu.RUnlock()

	return DiskMetrics{
		Mounts:      mounts,
		IO:          ioSummary,
		Devices:     devices,
		Breakdown:   bd,
		BreakdownAt: bdAt,
		Scanning:    scanning,
	}
}

func collectMounts() []DiskMount {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return nil
	}
	seenDev := make(map[string]bool)
	var mounts []DiskMount
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		dev, mp, fs := fields[0], fields[1], fields[2]
		if !allowedFSTypes[fs] {
			continue
		}
		if strings.HasPrefix(mp, "/snap/") ||
			strings.HasPrefix(mp, "/var/lib/docker/") ||
			strings.HasPrefix(mp, "/boot/efi") ||
			strings.HasPrefix(mp, "/run/") {
			continue
		}
		if seenDev[dev] {
			continue
		}
		total, free, avail, iTotal, iFree, err := statFS(mp)
		if err != nil || total == 0 {
			continue
		}
		seenDev[dev] = true
		used := uint64(0)
		if total >= free {
			used = total - free
		}
		// Match df semantics: used / (used + avail)
		usedPct := 0.0
		if used+avail > 0 {
			usedPct = round1(float64(used) / float64(used+avail) * 100)
		}
		iUsed := uint64(0)
		if iTotal >= iFree {
			iUsed = iTotal - iFree
		}
		mounts = append(mounts, DiskMount{
			Device:      dev,
			Mountpoint:  mp,
			FSType:      fs,
			TotalBytes:  total,
			UsedBytes:   used,
			FreeBytes:   free,
			AvailBytes:  avail,
			UsedPct:     usedPct,
			InodesTotal: iTotal,
			InodesUsed:  iUsed,
		})
	}
	sort.Slice(mounts, func(i, j int) bool {
		if mounts[i].Mountpoint == "/" {
			return true
		}
		if mounts[j].Mountpoint == "/" {
			return false
		}
		return mounts[i].Mountpoint < mounts[j].Mountpoint
	})
	return mounts
}

func (d *diskCollector) collectIO(now time.Time) (DiskIO, []DiskDeviceIO) {
	data, err := os.ReadFile("/proc/diskstats")
	if err != nil {
		return DiskIO{}, nil
	}
	curr := parseDiskStats(string(data))
	var summary DiskIO
	var devices []DiskDeviceIO

	elapsed := 0.0
	if !d.prevTime.IsZero() {
		elapsed = now.Sub(d.prevTime).Seconds()
	}

	names := make([]string, 0, len(curr))
	for name := range curr {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		c := curr[name]
		summary.ReadTotalBytes += c.readSectors * 512
		summary.WriteTotalBytes += c.writeSectors * 512

		dev := DiskDeviceIO{Name: name}
		if prev, ok := d.prevStats[name]; ok && elapsed > 0.1 {
			if c.readSectors >= prev.readSectors {
				dev.ReadBytesPerSec = round1(float64(c.readSectors-prev.readSectors) * 512 / elapsed)
			}
			if c.writeSectors >= prev.writeSectors {
				dev.WriteBytesPerSec = round1(float64(c.writeSectors-prev.writeSectors) * 512 / elapsed)
			}
			if c.reads >= prev.reads {
				dev.ReadIOPS = round1(float64(c.reads-prev.reads) / elapsed)
			}
			if c.writes >= prev.writes {
				dev.WriteIOPS = round1(float64(c.writes-prev.writes) / elapsed)
			}
			summary.ReadBytesPerSec += dev.ReadBytesPerSec
			summary.WriteBytesPerSec += dev.WriteBytesPerSec
			summary.ReadIOPS += dev.ReadIOPS
			summary.WriteIOPS += dev.WriteIOPS
		}
		devices = append(devices, dev)
	}

	summary.ReadBytesPerSec = round1(summary.ReadBytesPerSec)
	summary.WriteBytesPerSec = round1(summary.WriteBytesPerSec)
	summary.ReadIOPS = round1(summary.ReadIOPS)
	summary.WriteIOPS = round1(summary.WriteIOPS)

	d.prevStats = curr
	d.prevTime = now
	return summary, devices
}

func parseDiskStats(content string) map[string]diskStatRaw {
	all := make(map[string]diskStatRaw)
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 14 {
			continue
		}
		name := fields[2]
		if strings.HasPrefix(name, "loop") ||
			strings.HasPrefix(name, "ram") ||
			strings.HasPrefix(name, "sr") ||
			strings.HasPrefix(name, "dm-") ||
			strings.HasPrefix(name, "zram") {
			continue
		}
		all[name] = diskStatRaw{
			reads:        parseU64(fields, 3),
			readSectors:  parseU64(fields, 5),
			writes:       parseU64(fields, 7),
			writeSectors: parseU64(fields, 9),
		}
	}

	// Keep whole block devices only (skip partition entries like vda1/vda2 when vda exists)
	out := make(map[string]diskStatRaw, len(all))
	for name, st := range all {
		if isPartitionOfAny(name, all) {
			continue
		}
		out[name] = st
	}
	return out
}

func isPartitionOfAny(name string, all map[string]diskStatRaw) bool {
	if len(name) < 2 {
		return false
	}
	// nvme0n1p1 -> nvme0n1
	if idx := strings.LastIndexByte(name, 'p'); idx > 0 && isAllDigits(name[idx+1:]) {
		if _, ok := all[name[:idx]]; ok {
			return true
		}
	}
	// vda1 -> vda, sda2 -> sda
	end := len(name)
	for end > 0 && name[end-1] >= '0' && name[end-1] <= '9' {
		end--
	}
	if end < len(name) && end > 0 {
		if _, ok := all[name[:end]]; ok {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (d *diskCollector) scanBreakdown(ctx context.Context) {
	d.mu.Lock()
	if d.scanning {
		d.mu.Unlock()
		return
	}
	d.scanning = true
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		d.scanning = false
		d.mu.Unlock()
	}()

	topPaths := []string{
		"/var/lib/docker",
		"/opt",
		"/srv",
		"/var/log",
		"/var/cache",
		"/usr",
		"/root",
		"/home",
		"/tmp",
	}

	var results []DiskDirUsage
	for _, p := range topPaths {
		if ctx.Err() != nil {
			return
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		b, ok := duDirBytes(ctx, p)
		if !ok || b == 0 {
			continue
		}
		results = append(results, DiskDirUsage{Path: p, Bytes: b})
	}

	// Add /opt/* subdirectories so users can pinpoint app usage
	if entries, err := os.ReadDir("/opt"); err == nil {
		for _, e := range entries {
			if ctx.Err() != nil {
				return
			}
			if !e.IsDir() {
				continue
			}
			sub := filepath.Join("/opt", e.Name())
			b, ok := duDirBytes(ctx, sub)
			if !ok || b < 10*1024*1024 { // >= 10 MiB
				continue
			}
			results = append(results, DiskDirUsage{
				Path:       sub,
				Bytes:      b,
				IsSubdir:   true,
				ParentPath: "/opt",
			})
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].IsSubdir != results[j].IsSubdir {
			return !results[i].IsSubdir
		}
		return results[i].Bytes > results[j].Bytes
	})

	d.mu.Lock()
	d.breakdown = results
	d.breakdownAt = time.Now().Unix()
	d.mu.Unlock()
}

func duDirBytes(parent context.Context, path string) (uint64, bool) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nice", "-n", "19", "du", "-skx", path)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return 0, false
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return 0, false
	}
	kb, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, false
	}
	return kb * 1024, true
}
