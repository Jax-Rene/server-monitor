package alert

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"mime"
	"net"
	"net/smtp"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"server-monitor/internal/collector"
)

// EmailConfig configures outbound SMTP email alerts.
type EmailConfig struct {
	Host         string
	Port         int
	User         string
	Pass         string
	From         string
	To           []string
	TLSMode      string // auto, ssl, starttls, none
	DashboardURL string
}

// EmailConfigFromEnv loads SMTP configuration from environment variables.
func EmailConfigFromEnv() EmailConfig {
	port := 465
	if raw := strings.TrimSpace(os.Getenv("SMTP_PORT")); raw != "" {
		if p, err := strconv.Atoi(raw); err == nil && p > 0 && p <= 65535 {
			port = p
		}
	}
	user := strings.TrimSpace(os.Getenv("SMTP_USER"))
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	if from == "" {
		from = user
	}
	to := splitEmails(os.Getenv("ALERT_EMAIL_TO"))
	if len(to) == 0 && user != "" && strings.Contains(user, "@") {
		to = []string{user}
	}
	tlsMode := strings.ToLower(strings.TrimSpace(os.Getenv("SMTP_TLS_MODE")))
	if tlsMode == "" {
		tlsMode = "auto"
	}
	return EmailConfig{
		Host:         strings.TrimSpace(os.Getenv("SMTP_HOST")),
		Port:         port,
		User:         user,
		Pass:         os.Getenv("SMTP_PASS"),
		From:         from,
		To:           to,
		TLSMode:      tlsMode,
		DashboardURL: strings.TrimSpace(os.Getenv("DASHBOARD_URL")),
	}
}

func splitEmails(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		addr := strings.TrimSpace(p)
		if addr == "" || !strings.Contains(addr, "@") || seen[addr] {
			continue
		}
		seen[addr] = true
		out = append(out, addr)
	}
	return out
}

// EmailSender sends RFC 5322 + MIME multipart/alternative alert emails via SMTP.
type EmailSender struct {
	cfg EmailConfig
}

func NewEmailSender(cfg EmailConfig) *EmailSender {
	if cfg.Port <= 0 {
		cfg.Port = 465
	}
	if cfg.From == "" {
		cfg.From = cfg.User
	}
	if cfg.TLSMode == "" {
		cfg.TLSMode = "auto"
	}
	return &EmailSender{cfg: cfg}
}

func (s *EmailSender) Enabled() bool {
	return s.cfg.Host != "" && s.cfg.From != "" && len(s.cfg.To) > 0
}

func (s *EmailSender) Host() string {
	return s.cfg.Host
}

func (s *EmailSender) Port() int {
	return s.cfg.Port
}

func (s *EmailSender) MaskedRecipients() []string {
	out := make([]string, 0, len(s.cfg.To))
	for _, addr := range s.cfg.To {
		out = append(out, maskEmail(addr))
	}
	return out
}

func maskEmail(addr string) string {
	addr = strings.TrimSpace(addr)
	at := strings.IndexByte(addr, '@')
	if at <= 0 {
		return "***"
	}
	local := addr[:at]
	domain := addr[at:]
	if len(local) <= 1 {
		return local + "***" + domain
	}
	keep := 3
	if len(local) <= 3 {
		keep = 1
	}
	return local[:keep] + "***" + domain
}

func (s *EmailSender) useImplicitTLS() bool {
	switch s.cfg.TLSMode {
	case "ssl", "tls", "implicit":
		return true
	case "starttls", "none", "plain":
		return false
	default:
		return s.cfg.Port == 465
	}
}

func (s *EmailSender) Send(subject, plainBody, htmlBody string) error {
	if !s.Enabled() {
		return fmt.Errorf("email alerting is not configured (set SMTP_HOST, SMTP_USER/SMTP_FROM, ALERT_EMAIL_TO)")
	}

	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	deadline := time.Now().Add(12 * time.Second)
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	tlsCfg := &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}

	var conn net.Conn
	var err error
	if s.useImplicitTLS() {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", addr, err)
	}
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("smtp client: %w", err)
	}
	defer func() {
		_ = client.Close()
	}()

	if !s.useImplicitTLS() && s.cfg.TLSMode != "none" && s.cfg.TLSMode != "plain" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return fmt.Errorf("smtp starttls: %w", err)
			}
		} else if s.cfg.TLSMode == "starttls" {
			return fmt.Errorf("smtp server %s does not advertise STARTTLS", addr)
		}
	}

	if s.cfg.User != "" {
		auth := smtp.PlainAuth("", s.cfg.User, s.cfg.Pass, s.cfg.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}

	if err := client.Mail(s.cfg.From); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	for _, rcpt := range s.cfg.To {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("smtp RCPT TO %s: %w", maskEmail(rcpt), err)
		}
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	msg := buildMIMEMessage(s.cfg.From, s.cfg.To, subject, plainBody, htmlBody)
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp close data: %w", err)
	}
	_ = client.Quit()
	return nil
}

func buildMIMEMessage(from string, to []string, subject, plainBody, htmlBody string) []byte {
	var b bytes.Buffer
	boundary := randomBoundary()

	fmt.Fprintf(&b, "From: Server Monitor <%s>\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n", boundary)
	fmt.Fprintf(&b, "\r\n")

	fmt.Fprintf(&b, "--%s\r\n", boundary)
	fmt.Fprintf(&b, "Content-Type: text/plain; charset=UTF-8\r\n")
	fmt.Fprintf(&b, "Content-Transfer-Encoding: base64\r\n\r\n")
	fmt.Fprintf(&b, "%s\r\n\r\n", encodeBase64Wrapped(plainBody))

	fmt.Fprintf(&b, "--%s\r\n", boundary)
	fmt.Fprintf(&b, "Content-Type: text/html; charset=UTF-8\r\n")
	fmt.Fprintf(&b, "Content-Transfer-Encoding: base64\r\n\r\n")
	fmt.Fprintf(&b, "%s\r\n\r\n", encodeBase64Wrapped(htmlBody))

	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

func encodeBase64Wrapped(s string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(s))
	if len(encoded) <= 76 {
		return encoded
	}
	var b strings.Builder
	b.Grow(len(encoded) + len(encoded)/38)
	for i := 0; i < len(encoded); i += 76 {
		end := i + 76
		if end > len(encoded) {
			end = len(encoded)
		}
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(encoded[i:end])
	}
	return b.String()
}

func randomBoundary() string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("sm-boundary-%d", time.Now().UnixNano())
	}
	return "sm-" + hex.EncodeToString(buf[:])
}

// RenderAlertEmail builds subject, plain-text, and HTML bodies for a batched alert/recovery email.
func RenderAlertEmail(hostname, dashboardURL string, firing, resolved []AlertEvent, snap collector.Snapshot) (subject, plain, htmlBody string) {
	if hostname == "" {
		hostname = snap.Host.Hostname
	}
	if hostname == "" {
		hostname = "unknown-host"
	}

	hasCrit := false
	hasWarn := false
	for _, e := range firing {
		if e.Severity == "critical" {
			hasCrit = true
		} else if e.Severity == "warning" {
			hasWarn = true
		}
	}

	badge := "RESOLVED"
	badgeColor := "#10b981"
	prefix := "已恢复"
	if hasCrit {
		badge = "CRITICAL"
		badgeColor = "#ef4444"
		prefix = "严重告警"
	} else if hasWarn {
		badge = "WARNING"
		badgeColor = "#f59e0b"
		prefix = "预警"
	}

	titleSnippet := "状态更新"
	if len(firing) == 1 && len(resolved) == 0 {
		titleSnippet = firing[0].Title
	} else if len(firing) > 1 {
		titleSnippet = fmt.Sprintf("%s 等 %d 项异常", firing[0].Title, len(firing))
	} else if len(resolved) == 1 {
		titleSnippet = resolved[0].Title
	} else if len(resolved) > 1 {
		titleSnippet = fmt.Sprintf("%d 项告警已恢复", len(resolved))
	}
	subject = fmt.Sprintf("[%s][%s] %s", prefix, hostname, titleSnippet)

	ts := time.Now().Format("2006-01-02 15:04:05 MST")
	var pt strings.Builder
	fmt.Fprintf(&pt, "服务器告警通知 — %s\n", hostname)
	fmt.Fprintf(&pt, "时间: %s\n\n", ts)
	if len(firing) > 0 {
		fmt.Fprintf(&pt, "【触发异常 (%d)】\n", len(firing))
		for _, e := range firing {
			fmt.Fprintf(&pt, "- [%s] %s\n  %s\n", strings.ToUpper(e.Severity), e.Title, e.Detail)
		}
		fmt.Fprintf(&pt, "\n")
	}
	if len(resolved) > 0 {
		fmt.Fprintf(&pt, "【已恢复 (%d)】\n", len(resolved))
		for _, e := range resolved {
			fmt.Fprintf(&pt, "- [RESOLVED] %s\n  %s\n", e.Title, e.Detail)
		}
		fmt.Fprintf(&pt, "\n")
	}
	appendPlainSnapshot(&pt, snap)
	if dashboardURL != "" {
		fmt.Fprintf(&pt, "\n查看监控面板: %s\n", dashboardURL)
	}

	htmlBody = buildHTMLCard(hostname, badge, badgeColor, ts, dashboardURL, firing, resolved, snap, false)
	return subject, pt.String(), htmlBody
}

// RenderTestEmail builds a test email confirming SMTP delivery works.
func RenderTestEmail(hostname, dashboardURL string, snap collector.Snapshot) (subject, plain, htmlBody string) {
	if hostname == "" {
		hostname = snap.Host.Hostname
	}
	if hostname == "" {
		hostname = "unknown-host"
	}
	ts := time.Now().Format("2006-01-02 15:04:05 MST")
	subject = fmt.Sprintf("[测试邮件][%s] 服务器邮件告警通道已就绪", hostname)

	var pt strings.Builder
	fmt.Fprintf(&pt, "这是一封来自 server-monitor 的测试邮件。\n")
	fmt.Fprintf(&pt, "主机: %s\n时间: %s\n\n", hostname, ts)
	fmt.Fprintf(&pt, "如果你收到这封邮件，说明 SMTP 告警通道配置正确，服务器出现异常预警时将会及时通知你。\n\n")
	appendPlainSnapshot(&pt, snap)
	if dashboardURL != "" {
		fmt.Fprintf(&pt, "\n查看监控面板: %s\n", dashboardURL)
	}

	htmlBody = buildHTMLCard(hostname, "TEST OK", "#22d3ee", ts, dashboardURL, nil, nil, snap, true)
	return subject, pt.String(), htmlBody
}

func appendPlainSnapshot(b *strings.Builder, snap collector.Snapshot) {
	rootUsed, rootAvail := rootDiskSummary(snap)
	fmt.Fprintf(b, "【当前资源快照】\n")
	fmt.Fprintf(b, "- CPU: %.1f%% (Load %.2f / %.2f / %.2f)\n", snap.CPU.UsagePct, snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15)
	fmt.Fprintf(b, "- 内存: %.1f%% (已用 %s / 可用 %s)\n", snap.Memory.UsedPct, fmtBytes(snap.Memory.UsedBytes), fmtBytes(snap.Memory.AvailableBytes))
	fmt.Fprintf(b, "- Swap: %.1f%% (已用 %s / 总计 %s)\n", snap.Memory.SwapUsedPct, fmtBytes(snap.Memory.SwapUsedBytes), fmtBytes(snap.Memory.SwapTotalBytes))
	fmt.Fprintf(b, "- 磁盘(/): %s (可用 %s)\n", rootUsed, rootAvail)
	if snap.Docker.Available {
		fmt.Fprintf(b, "- Docker: %d/%d 运行中, %d 异常\n", snap.Docker.Running, snap.Docker.Total, snap.Docker.Unhealthy)
	}
	topCPU, topMem := topProcesses(snap.Processes, 3)
	if len(topCPU) > 0 {
		fmt.Fprintf(b, "- Top CPU: %s\n", formatTopCPU(topCPU))
	}
	if len(topMem) > 0 {
		fmt.Fprintf(b, "- Top 内存: %s\n", formatTopMem(topMem))
	}
}

func buildHTMLCard(hostname, badge, badgeColor, ts, dashboardURL string, firing, resolved []AlertEvent, snap collector.Snapshot, isTest bool) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><body style="margin:0;padding:20px;background:#0f172a;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'PingFang SC','Microsoft YaHei',sans-serif;color:#e2e8f0;">`)
	b.WriteString(`<div style="max-width:620px;margin:0 auto;background:#111927;border:1px solid #263248;border-radius:12px;overflow:hidden;">`)

	fmt.Fprintf(&b, `<div style="padding:18px 22px;border-bottom:1px solid #263248;display:flex;align-items:center;justify-content:space-between;">
<div style="font-size:17px;font-weight:700;color:#f8fafc;">%s</div>
<span style="display:inline-block;padding:3px 10px;border-radius:999px;background:%s;color:#0b1120;font-size:11px;font-weight:700;letter-spacing:0.04em;">%s</span>
</div>`, html.EscapeString(hostname), badgeColor, html.EscapeString(badge))

	b.WriteString(`<div style="padding:18px 22px;">`)
	fmt.Fprintf(&b, `<div style="font-size:12px;color:#94a3b8;margin-bottom:14px;">时间：%s</div>`, html.EscapeString(ts))

	if isTest {
		b.WriteString(`<div style="padding:12px 14px;border-radius:8px;background:rgba(34,211,238,0.1);border:1px solid rgba(34,211,238,0.3);color:#cffafe;font-size:13.5px;margin-bottom:16px;">SMTP 告警邮件通道测试成功。当服务器 CPU、内存、Swap、磁盘空间（含提前预计打满）、Docker 容器或系统服务即将出问题时，你会收到预警邮件。</div>`)
	}

	if len(firing) > 0 {
		fmt.Fprintf(&b, `<div style="font-size:12px;font-weight:600;color:#f87171;margin:0 0 8px;">触发异常 (%d)</div>`, len(firing))
		for _, e := range firing {
			accent := "#f59e0b"
			bg := "rgba(245,158,11,0.08)"
			if e.Severity == "critical" {
				accent = "#ef4444"
				bg = "rgba(239,68,68,0.10)"
			}
			fmt.Fprintf(&b, `<div style="padding:10px 12px;margin-bottom:8px;border-radius:8px;background:%s;border-left:3px solid %s;">
<div style="font-size:13.5px;font-weight:600;color:#f8fafc;">[%s] %s</div>
<div style="font-size:12.5px;color:#cbd5e1;margin-top:3px;">%s</div>
</div>`, bg, accent, strings.ToUpper(html.EscapeString(e.Severity)), html.EscapeString(e.Title), html.EscapeString(e.Detail))
		}
	}

	if len(resolved) > 0 {
		fmt.Fprintf(&b, `<div style="font-size:12px;font-weight:600;color:#34d399;margin:14px 0 8px;">已恢复 (%d)</div>`, len(resolved))
		for _, e := range resolved {
			fmt.Fprintf(&b, `<div style="padding:10px 12px;margin-bottom:8px;border-radius:8px;background:rgba(16,185,129,0.08);border-left:3px solid #10b981;">
<div style="font-size:13.5px;font-weight:600;color:#d1fae5;">%s</div>
<div style="font-size:12.5px;color:#94a3b8;margin-top:3px;">%s</div>
</div>`, html.EscapeString(e.Title), html.EscapeString(e.Detail))
		}
	}

	rootUsed, rootAvail := rootDiskSummary(snap)
	dockerStr := "N/A"
	if snap.Docker.Available {
		dockerStr = fmt.Sprintf("%d/%d 运行 · %d 异常", snap.Docker.Running, snap.Docker.Total, snap.Docker.Unhealthy)
	}

	b.WriteString(`<div style="font-size:12px;font-weight:600;color:#94a3b8;margin:16px 0 8px;">当前资源快照</div>`)
	b.WriteString(`<table style="width:100%;border-collapse:collapse;font-size:12.5px;background:#0b1120;border:1px solid #1e293b;border-radius:8px;">`)
	rows := [][2]string{
		{"CPU", fmt.Sprintf("%.1f%% (Load %.2f / %.2f / %.2f)", snap.CPU.UsagePct, snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15)},
		{"内存", fmt.Sprintf("%.1f%% · 已用 %s · 可用 %s", snap.Memory.UsedPct, fmtBytes(snap.Memory.UsedBytes), fmtBytes(snap.Memory.AvailableBytes))},
		{"Swap", fmt.Sprintf("%.1f%% · 已用 %s / %s", snap.Memory.SwapUsedPct, fmtBytes(snap.Memory.SwapUsedBytes), fmtBytes(snap.Memory.SwapTotalBytes))},
		{"磁盘 (/)", fmt.Sprintf("%s · 可用 %s", rootUsed, rootAvail)},
		{"Docker", dockerStr},
	}
	topCPU, topMem := topProcesses(snap.Processes, 3)
	if len(topCPU) > 0 {
		rows = append(rows, [2]string{"Top CPU", formatTopCPU(topCPU)})
	}
	if len(topMem) > 0 {
		rows = append(rows, [2]string{"Top 内存", formatTopMem(topMem)})
	}
	for _, r := range rows {
		fmt.Fprintf(&b, `<tr><td style="padding:7px 12px;color:#64748b;border-bottom:1px solid #1e293b;width:96px;">%s</td><td style="padding:7px 12px;color:#e2e8f0;border-bottom:1px solid #1e293b;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;">%s</td></tr>`, html.EscapeString(r[0]), html.EscapeString(r[1]))
	}
	b.WriteString(`</table>`)

	if dashboardURL != "" {
		fmt.Fprintf(&b, `<div style="margin-top:18px;text-align:center;"><a href="%s" style="display:inline-block;padding:9px 18px;border-radius:8px;background:#22d3ee;color:#08121e;font-weight:700;font-size:13px;text-decoration:none;">打开实时监控面板</a></div>`, html.EscapeString(dashboardURL))
	}

	b.WriteString(`</div><div style="padding:12px 22px;border-top:1px solid #1e293b;font-size:11px;color:#64748b;">由 server-monitor 自动发送</div></div></body></html>`)
	return b.String()
}

func rootDiskSummary(snap collector.Snapshot) (used, avail string) {
	for _, m := range snap.Disk.Mounts {
		if m.Mountpoint == "/" {
			return fmt.Sprintf("%.1f%% (%s / %s)", m.UsedPct, fmtBytes(m.UsedBytes), fmtBytes(m.TotalBytes)), fmtBytes(m.AvailBytes)
		}
	}
	return "N/A", "N/A"
}

func topProcesses(procs []collector.ProcessInfo, n int) (byCPU, byMem []collector.ProcessInfo) {
	if len(procs) == 0 || n <= 0 {
		return nil, nil
	}
	c := make([]collector.ProcessInfo, len(procs))
	copy(c, procs)
	sort.Slice(c, func(i, j int) bool {
		if c[i].CPUPct != c[j].CPUPct {
			return c[i].CPUPct > c[j].CPUPct
		}
		return c[i].MemRSS > c[j].MemRSS
	})
	if len(c) > n {
		c = c[:n]
	}

	m := make([]collector.ProcessInfo, len(procs))
	copy(m, procs)
	sort.Slice(m, func(i, j int) bool {
		if m[i].MemRSS != m[j].MemRSS {
			return m[i].MemRSS > m[j].MemRSS
		}
		return m[i].CPUPct > m[j].CPUPct
	})
	if len(m) > n {
		m = m[:n]
	}
	return c, m
}

func formatTopCPU(procs []collector.ProcessInfo) string {
	parts := make([]string, 0, len(procs))
	for _, p := range procs {
		parts = append(parts, fmt.Sprintf("%s (%.1f%%)", p.Name, p.CPUPct))
	}
	return strings.Join(parts, ", ")
}

func formatTopMem(procs []collector.ProcessInfo) string {
	parts := make([]string, 0, len(procs))
	for _, p := range procs {
		parts = append(parts, fmt.Sprintf("%s (%s)", p.Name, fmtBytes(p.MemRSS)))
	}
	return strings.Join(parts, ", ")
}

func fmtBytes(b uint64) string {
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
