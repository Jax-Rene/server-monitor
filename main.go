package main

import (
	"context"
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"server-monitor/internal/alert"
	"server-monitor/internal/collector"
	"server-monitor/internal/server"
	"server-monitor/internal/storage"
)

//go:embed web/*
var embeddedWeb embed.FS

func main() {
	defaultListen := envOr("LISTEN_ADDR", "127.0.0.1:18087")
	defaultDataDir := envOr("DATA_DIR", "/opt/server-monitor/data")
	defaultPublicIP := envOr("PUBLIC_IP", "")
	defaultAPIKey := envOr("API_KEY", "")
	watchedServices := splitCSV(envOr("WATCHED_SERVICES", ""))

	listenAddr := flag.String("listen", defaultListen, "HTTP listen address")
	dataDir := flag.String("data-dir", defaultDataDir, "Directory for persistent history storage")
	publicIP := flag.String("public-ip", defaultPublicIP, "Optional public IP label shown in UI")
	apiKey := flag.String("api-key", defaultAPIKey, "Optional API key for authentication")
	flag.Parse()

	webSub, err := fs.Sub(embeddedWeb, "web")
	if err != nil {
		log.Fatalf("embed fs: %v", err)
	}

	hist, err := storage.NewHistoryStore(*dataDir)
	if err != nil {
		log.Fatalf("init history store (%s): %v", *dataDir, err)
	}

	alertCfg := alert.ConfigFromEnv()
	alertEngine := alert.NewEngine(alertCfg, hist.Query)
	if alertCfg.Email.Host != "" {
		log.Printf("email alerting configured: %s:%d -> %v", alertCfg.Email.Host, alertCfg.Email.Port, alertEngine.Status().Email.Recipients)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	col := collector.New(*publicIP, watchedServices, func(pt collector.HistoryPoint, snap collector.Snapshot) {
		hist.Add(pt)
		alertEngine.Evaluate(snap)
	})
	col.Start(ctx)
	hist.StartCompactor(ctx)

	srv := server.New(col, hist, alertEngine, *apiKey, webSub)
	if *apiKey != "" {
		log.Println("API key authentication enabled")
	} else {
		log.Println("API key authentication disabled (set API_KEY to protect endpoints)")
	}
	httpSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("server-monitor v%s listening on http://%s (data: %s)", server.Version, *listenAddr, *dataDir)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Println("shutting down server-monitor...")
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = httpSrv.Shutdown(shutdownCtx)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
