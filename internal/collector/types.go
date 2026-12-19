package collector

import "time"

// Snapshot is the complete immutable view of server state pushed over API/SSE.
type Snapshot struct {
	Timestamp   int64          `json:"timestamp"`
	CollectedAt string         `json:"collectedAt"`
	Host        HostInfo       `json:"host"`
	CPU         CPUMetrics     `json:"cpu"`
	Memory      MemoryMetrics  `json:"memory"`
	Disk        DiskMetrics    `json:"disk"`
	Network     NetworkMetrics `json:"network"`
	Processes   []ProcessInfo  `json:"processes"`
	Docker      DockerSummary  `json:"docker"`
	Services    []ServiceInfo  `json:"services"`
	Alerts      []AlertItem    `json:"alerts"`
}

type HostInfo struct {
	Hostname  string `json:"hostname"`
	OS        string `json:"os"`
	Kernel    string `json:"kernel"`
	Arch      string `json:"arch"`
	CPUModel  string `json:"cpuModel"`
	CPUCores  int    `json:"cpuCores"`
	UptimeSec uint64 `json:"uptimeSec"`
	BootTime  int64  `json:"bootTime"`
	PublicIP  string `json:"publicIp,omitempty"`
}

type CPUMetrics struct {
	UsagePct   float64   `json:"usagePct"`
	UserPct    float64   `json:"userPct"`
	SysPct     float64   `json:"sysPct"`
	IOWaitPct  float64   `json:"iowaitPct"`
	IdlePct    float64   `json:"idlePct"`
	StealPct   float64   `json:"stealPct"`
	PerCorePct []float64 `json:"perCorePct"`
	Load1      float64   `json:"load1"`
	Load5      float64   `json:"load5"`
	Load15     float64   `json:"load15"`
	ProcRun    int       `json:"procRun"`
	ProcTotal  int       `json:"procTotal"`
}

type MemoryMetrics struct {
	TotalBytes     uint64  `json:"totalBytes"`
	UsedBytes      uint64  `json:"usedBytes"`
	FreeBytes      uint64  `json:"freeBytes"`
	AvailableBytes uint64  `json:"availableBytes"`
	BuffCacheBytes uint64  `json:"buffCacheBytes"`
	UsedPct        float64 `json:"usedPct"`
	SwapTotalBytes uint64  `json:"swapTotalBytes"`
	SwapUsedBytes  uint64  `json:"swapUsedBytes"`
	SwapFreeBytes  uint64  `json:"swapFreeBytes"`
	SwapUsedPct    float64 `json:"swapUsedPct"`
}

type DiskMetrics struct {
	Mounts      []DiskMount    `json:"mounts"`
	IO          DiskIO         `json:"io"`
	Devices     []DiskDeviceIO `json:"devices"`
	Breakdown   []DiskDirUsage `json:"breakdown"`
	BreakdownAt int64          `json:"breakdownAt"`
	Scanning    bool           `json:"scanning"`
}

type DiskMount struct {
	Device      string  `json:"device"`
	Mountpoint  string  `json:"mountpoint"`
	FSType      string  `json:"fsType"`
	TotalBytes  uint64  `json:"totalBytes"`
	UsedBytes   uint64  `json:"usedBytes"`
	FreeBytes   uint64  `json:"freeBytes"`
	AvailBytes  uint64  `json:"availBytes"`
	UsedPct     float64 `json:"usedPct"`
	InodesTotal uint64  `json:"inodesTotal"`
	InodesUsed  uint64  `json:"inodesUsed"`
}

type DiskIO struct {
	ReadBytesPerSec  float64 `json:"readBytesPerSec"`
	WriteBytesPerSec float64 `json:"writeBytesPerSec"`
	ReadIOPS         float64 `json:"readIops"`
	WriteIOPS        float64 `json:"writeIops"`
	ReadTotalBytes   uint64  `json:"readTotalBytes"`
	WriteTotalBytes  uint64  `json:"writeTotalBytes"`
}

type DiskDeviceIO struct {
	Name             string  `json:"name"`
	ReadBytesPerSec  float64 `json:"readBytesPerSec"`
	WriteBytesPerSec float64 `json:"writeBytesPerSec"`
	ReadIOPS         float64 `json:"readIops"`
	WriteIOPS        float64 `json:"writeIops"`
}

type DiskDirUsage struct {
	Path       string `json:"path"`
	Bytes      uint64 `json:"bytes"`
	IsSubdir   bool   `json:"isSubdir"`
	ParentPath string `json:"parentPath,omitempty"`
}

type NetworkMetrics struct {
	PrimaryRxBps  float64        `json:"primaryRxBps"`
	PrimaryTxBps  float64        `json:"primaryTxBps"`
	PrimaryRxTot  uint64         `json:"primaryRxTotal"`
	PrimaryTxTot  uint64         `json:"primaryTxTotal"`
	PrimaryIfaces []string       `json:"primaryIfaces"`
	Interfaces    []NetInterface `json:"interfaces"`
	TCP           TCPStates      `json:"tcp"`
}

type NetInterface struct {
	Name      string  `json:"name"`
	RxBps     float64 `json:"rxBps"`
	TxBps     float64 `json:"txBps"`
	RxBytes   uint64  `json:"rxBytes"`
	TxBytes   uint64  `json:"txBytes"`
	RxPackets uint64  `json:"rxPackets"`
	TxPackets uint64  `json:"txPackets"`
	RxErrors  uint64  `json:"rxErrors"`
	TxErrors  uint64  `json:"txErrors"`
	IsPrimary bool    `json:"isPrimary"`
}

type TCPStates struct {
	Established int `json:"established"`
	TimeWait    int `json:"timeWait"`
	Listen      int `json:"listen"`
	CloseWait   int `json:"closeWait"`
	Total       int `json:"total"`
}

type ProcessInfo struct {
	PID     int     `json:"pid"`
	Name    string  `json:"name"`
	User    string  `json:"user"`
	State   string  `json:"state"`
	CPUPct  float64 `json:"cpuPct"`
	MemRSS  uint64  `json:"memRss"`
	MemPct  float64 `json:"memPct"`
	Command string  `json:"command"`
}

type DockerSummary struct {
	Available     bool            `json:"available"`
	Error         string          `json:"error,omitempty"`
	Total         int             `json:"total"`
	Running       int             `json:"running"`
	Healthy       int             `json:"healthy"`
	Unhealthy     int             `json:"unhealthy"`
	Stopped       int             `json:"stopped"`
	TotalMemBytes uint64          `json:"totalMemBytes"`
	TotalCPUPct   float64         `json:"totalCpuPct"`
	Containers    []ContainerInfo `json:"containers"`
	UpdatedAt     int64           `json:"updatedAt"`
}

type ContainerInfo struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Image         string   `json:"image"`
	State         string   `json:"state"`
	Status        string   `json:"status"`
	Health        string   `json:"health"`
	Created       int64    `json:"created"`
	Ports         []string `json:"ports"`
	CPUPct        float64  `json:"cpuPct"`
	MemUsedBytes  uint64   `json:"memUsedBytes"`
	MemLimitBytes uint64   `json:"memLimitBytes"`
	MemPct        float64  `json:"memPct"`
	NetRxBytes    uint64   `json:"netRxBytes"`
	NetTxBytes    uint64   `json:"netTxBytes"`
	BlockRead     uint64   `json:"blockRead"`
	BlockWrite    uint64   `json:"blockWrite"`
}

type ServiceInfo struct {
	Unit        string `json:"unit"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ActiveState string `json:"activeState"`
	SubState    string `json:"subState"`
	MemoryBytes uint64 `json:"memoryBytes"`
	UptimeSec   uint64 `json:"uptimeSec"`
}

type AlertItem struct {
	Key       string `json:"key"`
	Severity  string `json:"severity"` // info, warning, critical
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Timestamp int64  `json:"timestamp"`
}

// HistoryPoint is a compact metric record for in-memory and JSONL storage.
type HistoryPoint struct {
	TS           int64   `json:"ts"`
	CPUPct       float64 `json:"cpu"`
	CPUIOWait    float64 `json:"iow"`
	Load1        float64 `json:"l1"`
	MemPct       float64 `json:"mem"`
	SwapPct      float64 `json:"swp"`
	NetRxBps     float64 `json:"rx"`
	NetTxBps     float64 `json:"tx"`
	DiskReadBps  float64 `json:"dr"`
	DiskWriteBps float64 `json:"dw"`
	DiskUsedPct  float64 `json:"du"`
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

func nowUnix() int64 {
	return time.Now().Unix()
}
