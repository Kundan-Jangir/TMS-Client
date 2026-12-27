package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"tms/internal/config"
	"tms/internal/db"
	"tms/internal/server"
	"tms/internal/tg"
)

func main() {
	dataDir := flag.String("data", "./data", "Directory for config.json and music.db")
	listen := flag.String("listen", "", "Override HTTP listen address (e.g. 127.0.0.1:8080)")
	flag.Parse()

	cfg, err := config.LoadOrCreate(*dataDir)
	if err != nil {
		log.Fatalf("config error: %v", err)
	}
	if *listen != "" {
		cfg.ListenAddr = *listen
	}

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("sqlite error: %v", err)
	}
	defer store.Close()

	srv := server.New(cfg, store, tg.StubSource{})

	go func() {
		fmt.Printf("TMS Music Engine listening on http://%s\n", cfg.ListenAddr)
		fmt.Printf("  OpenSubsonic : http://%s/rest/ping.view?f=json&u=%s&p=%s\n", cfg.ListenAddr, cfg.Username, cfg.Password)
		fmt.Printf("  BitChord     : http://%s/music/%s/manifest.json\n", cfg.ListenAddr, cfg.Secret)
		fmt.Printf("  SQLite DB    : %s (WAL + FTS5)\n", cfg.DBPath)
		if err := srv.Start(); err != nil {
			log.Printf("server stopped: %v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Stop(ctx)
}
