// benchwarmer keeps self-hosted GitHub Actions runners ready on a Docker host: a few idle per repo, more while jobs
// are queued, each a just-in-time runner that takes one job and is gone. It works with personal accounts, where a
// runner can only belong to one repo, by registering runners per repo from one shared pool of capacity.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "benchwarmer:", err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", "benchwarmer.yaml", "config file")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		return errors.New("GITHUB_TOKEN is not set")
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	s := NewScaler(cfg, &GitHub{Token: token, Base: "https://api.github.com"}, Docker{}, log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := s.CheckPrivate(ctx); err != nil {
		return fmt.Errorf("looking up repos: %w", err)
	}
	if s.Served() == 0 {
		return errors.New("no private repos to serve")
	}

	if cfg.Listen != "" {
		srv := &http.Server{Addr: cfg.Listen, ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				http.NotFound(w, r)
				return
			}
			if !s.Healthy() {
				http.Error(w, "no recent successful tick", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "ok")
		})}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("health endpoint", "err", err)
			}
		}()
		defer srv.Close()
	}

	log.Info("benchwarmer started", "version", version, "owner", cfg.Owner, "repos", s.Served(), "max_total", cfg.MaxTotal)
	t := time.NewTicker(cfg.PollInterval.Duration)
	defer t.Stop()
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Error("tick", "err", err)
		}
		select {
		case <-ctx.Done():
			// Runners keep going; the next start picks them up again.
			log.Info("stopping")
			return nil
		case <-t.C:
		}
	}
}
