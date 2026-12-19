package alert

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"server-monitor/internal/collector"
)

const (
	defaultRecoveryFor = 60 * time.Second
	maxRecentEvents    = 50
)

// Thresholds controls pre-failure alerting rules.
type Thresholds struct {
	CPUWarn       float64 `json:"cpuWarnPct"`
	CPUCrit       float64 `json:"cpuCritPct"`
	LoadWarnMult  float64 `json:"loadWarnMult"`
	LoadCritMult  float64 `json:"loadCritMult"`
	MemWarn       float64 `json:"memWarnPct"`
	MemCrit       float64 `json:"memCritPct"`
	MemAvailMinMB float64 `json:"memAvailMinMb"`
	SwapWarn      float64 `json:"swapWarnPct"`
	SwapCrit      float64 `json:"swapCritPct"`
	DiskWarn      float64 `json:"diskWarnPct"`
	DiskCrit      float64 `json:"diskCritPct"`
	DiskFreeMinGB float64 `json:"diskFreeMinGb"`
	InodeWarn     float64 `json:"inodeWarnPct"`
	InodeCrit     float64 `json:"inodeCritPct"`
}

func DefaultThresholds() Thresholds {
	return Thresholds{
		CPUWarn:       85,
		CPUCrit:       95,
		LoadWarnMult:  2.0,
		LoadCritMult:  3.0,
		MemWarn:       85,
		MemCrit:       92,
		MemAvailMinMB: 200,
		SwapWarn:      50,
		SwapCrit:      80,
		DiskWarn:      85,
		DiskCrit:      92,
		DiskFreeMinGB: 3.0,
		InodeWarn:     85,
		InodeCrit:     95,
	}
}

func ThresholdsFromEnv() Thresholds {
	t := DefaultThresholds()
	t.CPUWarn = envFloat("ALERT_CPU_WARN", t.CPUWarn)
	t.CPUCrit = envFloat("ALERT_CPU_CRIT", t.CPUCrit)
	t.LoadWarnMult = envFloat("ALERT_LOAD_WARN_MULT", t.LoadWarnMult)
	t.LoadCritMult = envFloat("ALERT_LOAD_CRIT_MULT", t.LoadCritMult)
	t.MemWarn = envFloat("ALERT_MEM_WARN", t.MemWarn)
	t.MemCrit = envFloat("ALERT_MEM_CRIT", t.MemCrit)
	t.MemAvailMinMB = envFloat("ALERT_MEM_AVAIL_MIN_MB", t.MemAvailMinMB)
	t.SwapWarn = envFloat("ALERT_SWAP_WARN", t.SwapWarn)
	t.SwapCrit = envFloat("ALERT_SWAP_CRIT", t.SwapCrit)
	t.DiskWarn = envFloat("ALERT_DISK_WARN", t.DiskWarn)
	t.DiskCrit = envFloat("ALERT_DISK_CRIT", t.DiskCrit)
	t.DiskFreeMinGB = envFloat("ALERT_DISK_FREE_MIN_GB", t.DiskFreeMinGB)
	return t
}

// Config aggregates email, webhook, cooldown, and threshold settings.
type Config struct {
	Email        EmailConfig
	WebhookURL   string
	Cooldown     time.Duration
	RecoveryFor  time.Duration
	Thresholds   Thresholds
	DashboardURL string
}

func ConfigFromEnv() Config {
	emailCfg := EmailConfigFromEnv()
	cooldown := 30 * time.Minute
	if raw := strings.TrimSpace(os.Getenv("ALERT_COOLDOWN")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			cooldown = d
		}
	}
	return Config{
		Email:        emailCfg,
		WebhookURL:   strings.TrimSpace(os.Getenv("ALERT_WEBHOOK_URL")),
		Cooldown:     cooldown,
		RecoveryFor:  defaultRecoveryFor,
		Thresholds:   ThresholdsFromEnv(),
		DashboardURL: emailCfg.DashboardURL,
	}
}

// HistoryReader provides recent history points for predictive alerts (e.g., disk fill ETA).
type HistoryReader func(rangeStr string) []collector.HistoryPoint

// AlertEvent describes a single evaluated alert condition.
type AlertEvent struct {
	Key      string
	Severity string // warning, critical
	Title    string
	Detail   string
	For      time.Duration
}

type ruleState struct {
	firstSeen        time.Time
	lastSeen         time.Time
	clearedSince     time.Time
	notifiedSeverity string
	lastNotifiedAt   time.Time
	lastEvent        AlertEvent
}

// EventLogEntry records recent alert delivery attempts (visible via API).
type EventLogEntry struct {
	TS      int64  `json:"ts"`
	Type    string `json:"type"` // fire, resolve, test, error
	Channel string `json:"channel"`
	Summary string `json:"summary"`
	Error   string `json:"error,omitempty"`
}

// EmailStatus exposes non-secret email configuration info.
type EmailStatus struct {
	Enabled    bool     `json:"enabled"`
	Host       string   `json:"host,omitempty"`
	Port       int      `json:"port,omitempty"`
	Recipients []string `json:"recipients,omitempty"`
}

// StatusResponse is returned by GET /api/alerts/status.
type StatusResponse struct {
	Email          EmailStatus     `json:"email"`
	WebhookEnabled bool            `json:"webhookEnabled"`
	Cooldown       string          `json:"cooldown"`
	Thresholds     Thresholds      `json:"thresholds"`
	FiringCount    int             `json:"firingCount"`
	FiringKeys     []string        `json:"firingKeys"`
	RecentEvents   []EventLogEntry `json:"recentEvents"`
}

// TestResult is returned by POST /api/alerts/test.
type TestResult struct {
	OK      bool   `json:"ok"`
	Email   string `json:"email,omitempty"`
	Webhook string `json:"webhook,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Engine evaluates pre-failure conditions with debounce, escalation, cooldown, batching, and recovery.
type Engine struct {
	cfg     Config
	email   *EmailSender
	webhook *Notifier
	history HistoryReader
	nowFn   func() time.Time

	mu                sync.Mutex
	states            map[string]*ruleState
	dockerInitialized bool
	baselineExited    map[string]bool
	recent            []EventLogEntry

	// Optional test hooks (nil in production).
	sendEmailFn func(subject, plain, html string) error
	sendHookFn  func(hostname string, alerts []collector.AlertItem) error
}

func NewEngine(cfg Config, hist HistoryReader) *Engine {
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 30 * time.Minute
	}
	if cfg.RecoveryFor <= 0 {
		cfg.RecoveryFor = defaultRecoveryFor
	}
	if cfg.Thresholds == (Thresholds{}) {
		cfg.Thresholds = DefaultThresholds()
	}
	return &Engine{
		cfg:            cfg,
		email:          NewEmailSender(cfg.Email),
		webhook:        NewNotifier(cfg.WebhookURL, cfg.Cooldown),
		history:        hist,
		nowFn:          time.Now,
		states:         make(map[string]*ruleState),
		baselineExited: make(map[string]bool),
		recent:         make([]EventLogEntry, 0, maxRecentEvents),
	}
}

// Evaluate checks a snapshot against pre-failure rules and dispatches batched notifications.
func (e *Engine) Evaluate(snap collector.Snapshot) {
	now := e.nowFn()
	if snap.Timestamp > 0 && e.nowFn == nil {
		now = time.Unix(snap.Timestamp, 0)
	}

	events := e.collectConditions(snap)
	present := make(map[string]AlertEvent, len(events))
	for _, ev := range events {
		present[ev.Key] = ev
	}

	var toFire []AlertEvent
	var toResolve []AlertEvent

	e.mu.Lock()
	for key, ev := range present {
		st, exists := e.states[key]
		if !exists {
			st = &ruleState{firstSeen: now}
			e.states[key] = st
		} else if !st.clearedSince.IsZero() && st.notifiedSeverity == "" {
			// Reset debounce timer if condition flickered before notifying
			st.firstSeen = now
		}
		st.lastSeen = now
		st.clearedSince = time.Time{}
		st.lastEvent = ev

		if now.Sub(st.firstSeen) < ev.For {
			continue
		}

		escalated := st.notifiedSeverity == "warning" && ev.Severity == "critical"
		neverSent := st.notifiedSeverity == ""
		cooldownElapsed := now.Sub(st.lastNotifiedAt) >= e.cfg.Cooldown
		if neverSent || escalated || cooldownElapsed {
			st.notifiedSeverity = ev.Severity
			st.lastNotifiedAt = now
			toFire = append(toFire, ev)
		}
	}

	for key, st := range e.states {
		if _, ok := present[key]; ok {
			continue
		}
		if st.notifiedSeverity == "" {
			// Never notified and now cleared — drop immediately
			delete(e.states, key)
			continue
		}
		if st.clearedSince.IsZero() {
			st.clearedSince = now
			continue
		}
		if now.Sub(st.clearedSince) >= e.cfg.RecoveryFor {
			toResolve = append(toResolve, st.lastEvent)
			delete(e.states, key)
		}
	}
	e.mu.Unlock()

	if len(toFire) == 0 && len(toResolve) == 0 {
		return
	}

	e.dispatchAsync(snap, toFire, toResolve)
}

func (e *Engine) dispatchAsync(snap collector.Snapshot, firing, resolved []AlertEvent) {
	if e.sendEmailFn != nil || e.sendHookFn != nil {
		// Synchronous when test hooks are attached for deterministic assertions
		e.dispatch(snap, firing, resolved)
		return
	}
	go e.dispatch(snap, firing, resolved)
}

func (e *Engine) dispatch(snap collector.Snapshot, firing, resolved []AlertEvent) {
	hostname := snap.Host.Hostname
	if hostname == "" {
		hostname = "unknown-host"
	}

	if e.email.Enabled() || e.sendEmailFn != nil {
		subj, plain, htmlBody := RenderAlertEmail(hostname, e.cfg.DashboardURL, firing, resolved, snap)
		var err error
		if e.sendEmailFn != nil {
			err = e.sendEmailFn(subj, plain, htmlBody)
		} else {
			err = e.email.Send(subj, plain, htmlBody)
		}
		if err != nil {
			e.recordEvent("error", "email", subj, err.Error())
		} else {
			typ := "fire"
			if len(firing) == 0 && len(resolved) > 0 {
				typ = "resolve"
			}
			e.recordEvent(typ, "email", subj, "")
		}
	}

	if e.webhook.Enabled() || e.sendHookFn != nil {
		items := make([]collector.AlertItem, 0, len(firing)+len(resolved))
		for _, f := range firing {
			items = append(items, collector.AlertItem{
				Key:       f.Key,
				Severity:  f.Severity,
				Title:     f.Title,
				Detail:    f.Detail,
				Timestamp: snap.Timestamp,
			})
		}
		for _, r := range resolved {
			items = append(items, collector.AlertItem{
				Key:       "resolved_" + r.Key,
				Severity:  "info",
				Title:     "[已恢复] " + r.Title,
				Detail:    r.Detail,
				Timestamp: snap.Timestamp,
			})
		}
		if len(items) > 0 {
			if e.sendHookFn != nil {
				if err := e.sendHookFn(hostname, items); err != nil {
					e.recordEvent("error", "webhook", items[0].Title, err.Error())
				} else {
					e.recordEvent("fire", "webhook", items[0].Title, "")
				}
			} else {
				e.webhook.SendImmediate(hostname, items)
				e.recordEvent("fire", "webhook", items[0].Title, "")
			}
		}
	}
}

func (e *Engine) collectConditions(snap collector.Snapshot) []AlertEvent {
	t := e.cfg.Thresholds
	var out []AlertEvent

	// CPU sustained high
	if snap.CPU.UsagePct >= t.CPUCrit {
		out = append(out, AlertEvent{
			Key:      "cpu_high",
			Severity: "critical",
			Title:    fmt.Sprintf("CPU 使用率严重过高 (%.1f%%)", snap.CPU.UsagePct),
			Detail:   fmt.Sprintf("已超过严重阈值 %.0f%%（Load %.2f / %.2f / %.2f）", t.CPUCrit, snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15),
			For:      60 * time.Second,
		})
	} else if snap.CPU.UsagePct >= t.CPUWarn {
		out = append(out, AlertEvent{
			Key:      "cpu_high",
			Severity: "warning",
			Title:    fmt.Sprintf("CPU 使用率偏高 (%.1f%%)", snap.CPU.UsagePct),
			Detail:   fmt.Sprintf("已超过预警阈值 %.0f%%（Load %.2f / %.2f / %.2f）", t.CPUWarn, snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15),
			For:      60 * time.Second,
		})
	}

	// Load average vs CPU cores
	if cores := float64(snap.Host.CPUCores); cores > 0 {
		ratio := snap.CPU.Load5 / cores
		if ratio >= t.LoadCritMult {
			out = append(out, AlertEvent{
				Key:      "load_high",
				Severity: "critical",
				Title:    fmt.Sprintf("系统负载过高 (Load5 %.2f / %.0f 核)", snap.CPU.Load5, cores),
				Detail:   fmt.Sprintf("5 分钟平均负载达到核心数的 %.2f 倍（阈值 %.1fx）", ratio, t.LoadCritMult),
				For:      60 * time.Second,
			})
		} else if ratio >= t.LoadWarnMult {
			out = append(out, AlertEvent{
				Key:      "load_high",
				Severity: "warning",
				Title:    fmt.Sprintf("系统负载偏高 (Load5 %.2f / %.0f 核)", snap.CPU.Load5, cores),
				Detail:   fmt.Sprintf("5 分钟平均负载达到核心数的 %.2f 倍（阈值 %.1fx）", ratio, t.LoadWarnMult),
				For:      60 * time.Second,
			})
		}
	}

	// Memory & available bytes (OOM pre-failure)
	availMB := float64(snap.Memory.AvailableBytes) / (1024 * 1024)
	if snap.Memory.TotalBytes > 0 {
		if snap.Memory.UsedPct >= t.MemCrit || (t.MemAvailMinMB > 0 && availMB > 0 && availMB < t.MemAvailMinMB) {
			out = append(out, AlertEvent{
				Key:      "mem_high",
				Severity: "critical",
				Title:    fmt.Sprintf("内存即将耗尽 (%.1f%%，可用 %.0f MiB)", snap.Memory.UsedPct, availMB),
				Detail:   fmt.Sprintf("已用 %s / %s，存在触发 OOM Killer 风险", fmtBytes(snap.Memory.UsedBytes), fmtBytes(snap.Memory.TotalBytes)),
				For:      30 * time.Second,
			})
		} else if snap.Memory.UsedPct >= t.MemWarn {
			out = append(out, AlertEvent{
				Key:      "mem_high",
				Severity: "warning",
				Title:    fmt.Sprintf("内存使用率偏高 (%.1f%%)", snap.Memory.UsedPct),
				Detail:   fmt.Sprintf("已用 %s / %s，可用 %s", fmtBytes(snap.Memory.UsedBytes), fmtBytes(snap.Memory.TotalBytes), fmtBytes(snap.Memory.AvailableBytes)),
				For:      30 * time.Second,
			})
		}
	}

	// Swap pressure
	if snap.Memory.SwapTotalBytes > 0 {
		if snap.Memory.SwapUsedPct >= t.SwapCrit {
			out = append(out, AlertEvent{
				Key:      "swap_high",
				Severity: "critical",
				Title:    fmt.Sprintf("Swap 占用严重过高 (%.1f%%)", snap.Memory.SwapUsedPct),
				Detail:   fmt.Sprintf("已用 %s / %s，系统可能出现明显抖动", fmtBytes(snap.Memory.SwapUsedBytes), fmtBytes(snap.Memory.SwapTotalBytes)),
				For:      60 * time.Second,
			})
		} else if snap.Memory.SwapUsedPct >= t.SwapWarn {
			out = append(out, AlertEvent{
				Key:      "swap_high",
				Severity: "warning",
				Title:    fmt.Sprintf("Swap 占用偏高 (%.1f%%)", snap.Memory.SwapUsedPct),
				Detail:   fmt.Sprintf("已用 %s / %s，物理内存压力较大", fmtBytes(snap.Memory.SwapUsedBytes), fmtBytes(snap.Memory.SwapTotalBytes)),
				For:      60 * time.Second,
			})
		}
	}

	// Disk space & inodes on root mount
	for _, m := range snap.Disk.Mounts {
		if m.Mountpoint != "/" {
			continue
		}
		availGB := float64(m.AvailBytes) / (1024 * 1024 * 1024)
		if m.UsedPct >= t.DiskCrit || (t.DiskFreeMinGB > 0 && m.TotalBytes > 0 && availGB < t.DiskFreeMinGB) {
			out = append(out, AlertEvent{
				Key:      "disk_root_space",
				Severity: "critical",
				Title:    fmt.Sprintf("根分区磁盘空间即将耗尽 (%.1f%%，剩 %.2f GiB)", m.UsedPct, availGB),
				Detail:   fmt.Sprintf("请立即清理 Docker 镜像、日志或过期文件，以免服务写入失败"),
				For:      30 * time.Second,
			})
		} else if m.UsedPct >= t.DiskWarn {
			out = append(out, AlertEvent{
				Key:      "disk_root_space",
				Severity: "warning",
				Title:    fmt.Sprintf("根分区磁盘使用率偏高 (%.1f%%，剩 %.2f GiB)", m.UsedPct, availGB),
				Detail:   fmt.Sprintf("已超过预警阈值 %.0f%%，建议在面板查看「磁盘空间分布」", t.DiskWarn),
				For:      30 * time.Second,
			})
		}

		if m.InodesTotal > 0 {
			inodePct := float64(m.InodesUsed) / float64(m.InodesTotal) * 100
			if inodePct >= t.InodeCrit {
				out = append(out, AlertEvent{
					Key:      "disk_root_inode",
					Severity: "critical",
					Title:    fmt.Sprintf("根分区 Inode 即将耗尽 (%.1f%%)", inodePct),
					Detail:   "小文件数量过多，耗尽后将无法创建新文件",
					For:      30 * time.Second,
				})
			} else if inodePct >= t.InodeWarn {
				out = append(out, AlertEvent{
					Key:      "disk_root_inode",
					Severity: "warning",
					Title:    fmt.Sprintf("根分区 Inode 使用率偏高 (%.1f%%)", inodePct),
					Detail:   "建议排查产生大量小文件的目录",
					For:      30 * time.Second,
				})
			}
		}

		if ev := e.checkDiskFillPrediction(m.UsedPct); ev != nil {
			out = append(out, *ev)
		}
		break
	}

	// Docker containers (record pre-existing exited containers once so we never spam on old stopped test containers)
	if snap.Docker.Available {
		e.mu.Lock()
		if !e.dockerInitialized {
			for _, c := range snap.Docker.Containers {
				if c.State == "exited" && !strings.Contains(c.Status, "Exited (0)") {
					e.baselineExited[c.Name] = true
				}
			}
			e.dockerInitialized = true
		}
		e.mu.Unlock()

		for _, c := range snap.Docker.Containers {
			if c.Health == "unhealthy" {
				out = append(out, AlertEvent{
					Key:      "docker_unhealthy_" + c.Name,
					Severity: "critical",
					Title:    fmt.Sprintf("容器 %s 健康检查失败", c.Name),
					Detail:   c.Status,
					For:      30 * time.Second,
				})
			} else if c.State == "exited" && !strings.Contains(c.Status, "Exited (0)") {
				e.mu.Lock()
				isBaseline := e.baselineExited[c.Name]
				e.mu.Unlock()
				if !isBaseline {
					out = append(out, AlertEvent{
						Key:      "docker_exit_" + c.Name,
						Severity: "critical",
						Title:    fmt.Sprintf("容器 %s 异常退出", c.Name),
						Detail:   c.Status,
						For:      15 * time.Second,
					})
				}
			} else if c.State == "running" {
				// If a previously baseline-exited container is restarted and later exits again, alert next time.
				e.mu.Lock()
				delete(e.baselineExited, c.Name)
				e.mu.Unlock()
			}
		}
	}

	// Systemd services
	for _, svc := range snap.Services {
		if svc.ActiveState != "" && svc.ActiveState != "active" {
			out = append(out, AlertEvent{
				Key:      "systemd_" + svc.Unit,
				Severity: "critical",
				Title:    fmt.Sprintf("系统服务 %s 异常 (%s)", svc.Name, svc.ActiveState),
				Detail:   svc.Description,
				For:      20 * time.Second,
			})
		}
	}

	return out
}

func (e *Engine) checkDiskFillPrediction(currentUsedPct float64) *AlertEvent {
	if e.history == nil || currentUsedPct < 75 {
		return nil
	}
	pts := e.history("24h")
	etaHours, ratePerHour, ok := predictDiskFillHours(pts, currentUsedPct)
	if !ok || etaHours > 48 {
		return nil
	}
	return &AlertEvent{
		Key:      "disk_fill_soon",
		Severity: "warning",
		Title:    fmt.Sprintf("磁盘预计将在 %.0f 小时内写满", etaHours),
		Detail:   fmt.Sprintf("当前 %.1f%%，近期增长速率约 +%.2f%%/小时，建议提前清理空间", currentUsedPct, ratePerHour),
		For:      60 * time.Second,
	}
}

// predictDiskFillHours estimates hours until disk usage reaches 100% from history points.
func predictDiskFillHours(pts []collector.HistoryPoint, currentPct float64) (etaHours, ratePerHour float64, ok bool) {
	if len(pts) < 2 || currentPct >= 100 {
		return 0, 0, false
	}
	var first, last collector.HistoryPoint
	found := false
	for _, p := range pts {
		if p.DiskUsedPct <= 0 {
			continue
		}
		if !found {
			first = p
			found = true
		}
		last = p
	}
	if !found {
		return 0, 0, false
	}
	dtHours := float64(last.TS-first.TS) / 3600.0
	if dtHours < 2.0 {
		return 0, 0, false
	}
	delta := last.DiskUsedPct - first.DiskUsedPct
	ratePerHour = delta / dtHours
	if ratePerHour <= 0.05 {
		return 0, ratePerHour, false
	}
	etaHours = (100.0 - currentPct) / ratePerHour
	if etaHours <= 0 {
		return 0, ratePerHour, false
	}
	return etaHours, ratePerHour, true
}

func (e *Engine) Status() StatusResponse {
	e.mu.Lock()
	defer e.mu.Unlock()

	firingKeys := make([]string, 0)
	for k, st := range e.states {
		if st.notifiedSeverity != "" {
			firingKeys = append(firingKeys, k)
		}
	}
	recentCopy := make([]EventLogEntry, len(e.recent))
	copy(recentCopy, e.recent)

	return StatusResponse{
		Email: EmailStatus{
			Enabled:    e.email.Enabled(),
			Host:       e.email.Host(),
			Port:       e.email.Port(),
			Recipients: e.email.MaskedRecipients(),
		},
		WebhookEnabled: e.webhook.Enabled(),
		Cooldown:       e.cfg.Cooldown.String(),
		Thresholds:     e.cfg.Thresholds,
		FiringCount:    len(firingKeys),
		FiringKeys:     firingKeys,
		RecentEvents:   recentCopy,
	}
}

func (e *Engine) SendTest(snap collector.Snapshot) TestResult {
	res := TestResult{}
	if !e.email.Enabled() && !e.webhook.Enabled() && e.sendEmailFn == nil && e.sendHookFn == nil {
		res.Error = "尚未配置任何告警通道（请在 alert.env 中设置 SMTP_HOST/SMTP_USER/SMTP_PASS/ALERT_EMAIL_TO 或 ALERT_WEBHOOK_URL）"
		return res
	}

	var errs []string
	hostname := snap.Host.Hostname
	if hostname == "" {
		hostname = "unknown-host"
	}

	if e.email.Enabled() || e.sendEmailFn != nil {
		subj, plain, htmlBody := RenderTestEmail(hostname, e.cfg.DashboardURL, snap)
		var err error
		if e.sendEmailFn != nil {
			err = e.sendEmailFn(subj, plain, htmlBody)
		} else {
			err = e.email.Send(subj, plain, htmlBody)
		}
		if err != nil {
			res.Email = "failed"
			errs = append(errs, err.Error())
			e.recordEvent("error", "email", "测试邮件发送失败", err.Error())
		} else {
			res.Email = "sent"
			e.recordEvent("test", "email", "测试邮件发送成功", "")
		}
	}

	if e.webhook.Enabled() {
		e.webhook.SendImmediate(hostname, []collector.AlertItem{{
			Key:       "test_alert",
			Severity:  "info",
			Title:     "测试告警通知",
			Detail:    "server-monitor 告警通道连通正常",
			Timestamp: snap.Timestamp,
		}})
		res.Webhook = "sent"
		e.recordEvent("test", "webhook", "测试 Webhook 已触发", "")
	}

	if len(errs) > 0 {
		res.Error = strings.Join(errs, "; ")
		res.OK = false
		return res
	}
	res.OK = true
	return res
}

func (e *Engine) recordEvent(typ, channel, summary, errMsg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	entry := EventLogEntry{
		TS:      time.Now().Unix(),
		Type:    typ,
		Channel: channel,
		Summary: summary,
		Error:   errMsg,
	}
	e.recent = append([]EventLogEntry{entry}, e.recent...)
	if len(e.recent) > maxRecentEvents {
		e.recent = e.recent[:maxRecentEvents]
	}
}

func envFloat(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}
