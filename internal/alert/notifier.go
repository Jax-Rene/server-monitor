package alert

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"server-monitor/internal/collector"
)

type Notifier struct {
	webhookURL string
	cooldown   time.Duration
	client     *http.Client

	mu       sync.Mutex
	lastSent map[string]time.Time
}

func NewNotifier(webhookURL string, cooldown time.Duration) *Notifier {
	if cooldown <= 0 {
		cooldown = 15 * time.Minute
	}
	return &Notifier{
		webhookURL: strings.TrimSpace(webhookURL),
		cooldown:   cooldown,
		client:     &http.Client{Timeout: 5 * time.Second},
		lastSent:   make(map[string]time.Time),
	}
}

func (n *Notifier) Enabled() bool {
	return n.webhookURL != ""
}

// SendImmediate sends alert items immediately without per-key cooldown (used by Engine).
func (n *Notifier) SendImmediate(hostname string, alerts []collector.AlertItem) {
	if n.webhookURL == "" || len(alerts) == 0 {
		return
	}
	go func() {
		for _, a := range alerts {
			n.sendOne(hostname, a)
		}
	}()
}

func (n *Notifier) Notify(hostname string, alerts []collector.AlertItem) {
	if n.webhookURL == "" || len(alerts) == 0 {
		return
	}
	now := time.Now()
	var toSend []collector.AlertItem

	n.mu.Lock()
	for _, a := range alerts {
		// Only push warning/critical alerts via webhook
		if a.Severity != "warning" && a.Severity != "critical" {
			continue
		}
		if last, ok := n.lastSent[a.Key]; ok && now.Sub(last) < n.cooldown {
			continue
		}
		n.lastSent[a.Key] = now
		toSend = append(toSend, a)
	}
	n.mu.Unlock()

	if len(toSend) == 0 {
		return
	}

	go func() {
		for _, a := range toSend {
			n.sendOne(hostname, a)
		}
	}()
}

func (n *Notifier) sendOne(hostname string, a collector.AlertItem) {
	level := "WARNING"
	if a.Severity == "critical" {
		level = "CRITICAL"
	}
	text := fmt.Sprintf("[%s] %s\n%s\n%s", level, hostname, a.Title, a.Detail)

	var payload any
	u := strings.ToLower(n.webhookURL)
	switch {
	case strings.Contains(u, "feishu.cn") || strings.Contains(u, "larksuite.com"):
		payload = map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": text},
		}
	case strings.Contains(u, "dingtalk.com"):
		payload = map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": text},
		}
	default:
		payload = map[string]any{
			"host":      hostname,
			"severity":  a.Severity,
			"key":       a.Key,
			"title":     a.Title,
			"detail":    a.Detail,
			"timestamp": a.Timestamp,
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, n.webhookURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}
