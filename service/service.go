// Package service runs hivewire's watcher and web UI inside another program.
//
// hivewire's own binary uses it too, so an embedded hivewire behaves exactly
// like the standalone one: same providers, same history index, same UI.
//
//	svc, err := service.Start(ctx, []string{"--slots", "4"})
//	mux.Handle("/hivewire/", http.StripPrefix("/hivewire", svc.Handler()))
//	defer svc.Close()
//
// The web UI uses relative URLs, so it works under any path prefix.
package service

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jthunderbird/hivewire/internal/config"
	"github.com/jthunderbird/hivewire/internal/hub"
	"github.com/jthunderbird/hivewire/internal/provider"
	"github.com/jthunderbird/hivewire/internal/provider/agy"
	"github.com/jthunderbird/hivewire/internal/provider/claudebash"
	"github.com/jthunderbird/hivewire/internal/provider/claudecode"
	"github.com/jthunderbird/hivewire/internal/provider/codex"
	"github.com/jthunderbird/hivewire/internal/provider/omp"
	"github.com/jthunderbird/hivewire/internal/provider/ompdaemon"
	"github.com/jthunderbird/hivewire/internal/provider/opencode"
	"github.com/jthunderbird/hivewire/internal/store"
	"github.com/jthunderbird/hivewire/internal/web"
)

// Service is a running hivewire core: the hub fed by every provider, and the history index.
type Service struct {
	Config config.Config
	Hub    *hub.Hub
	Store  *store.Store

	cancel  context.CancelFunc
	done    chan struct{}
	flushed chan struct{}
}

// Load parses hivewire command-line style arguments (and config.toml) into a config.
func Load(args []string) (config.Config, error) { return config.Load(args) }

// Start loads the configuration from args (the same flags hivewire accepts) and starts
// polling. Stop it with Close.
func Start(ctx context.Context, args []string) (*Service, error) {
	cfg, err := config.Load(args)
	if err != nil {
		return nil, err
	}
	return StartConfig(ctx, cfg)
}

// StartConfig starts polling with an already loaded config.
func StartConfig(ctx context.Context, cfg config.Config) (*Service, error) {
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return nil, err
	}
	s := &Service{Config: cfg, Hub: hub.New(cfg.Slots, cfg.BufferBytes), done: make(chan struct{}), flushed: make(chan struct{})}
	idx, err := store.Open(cfg.IndexPath())
	if err != nil {
		log.Printf("history index: %v (starting empty)", err)
	}
	s.Store = idx

	// Transcripts already on disk at launch are indexed as history; only agents
	// that appear from now on take a live pane.
	providers := Providers(cfg, time.Duration(cfg.IdleDoneSec)*time.Second, time.Now())

	go func() {
		defer close(s.flushed)
		idx.RunFlusher(s.done, 5*time.Second)
	}()
	pctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go poll(pctx, providers, s.Hub, idx, time.Duration(cfg.PollMS)*time.Millisecond)
	return s, nil
}

// Handler serves the web UI and its API.
func (s *Service) Handler() http.Handler {
	srv := &web.Server{Hub: s.Hub, Store: s.Store, Roots: OverflowRoots(s.Config), Notify: s.Config.Notify}
	return srv.Handler()
}

// Close stops polling and writes the history index one last time. The index is
// written every few seconds, so returning without the final flush would lose
// everything learned since the previous one.
func (s *Service) Close() {
	s.cancel()
	close(s.done)
	<-s.flushed
}

// Providers builds the provider set hivewire polls.
func Providers(cfg config.Config, idle time.Duration, since time.Time) []provider.Provider {
	return []provider.Provider{
		claudecode.New(cfg.ClaudeRoot, idle, since),
		codex.New(cfg.CodexRoot, idle, since),
		opencode.New(cfg.OpenCodeDB, idle, since),
		omp.New(cfg.OmpRoot, idle, since),
		// claudebash reads the same projects directory as claudecode — a
		// background Bash task is discovered from the session/subagent
		// transcript it was launched in, not a dedicated root of its own.
		claudebash.New(cfg.ClaudeRoot, idle, since),
		// ompdaemon has a root of its own, and also reads the sessions
		// directory to place a daemon's owner in the spawn tree. It takes no
		// idle timeout: a daemon's state file answers the question directly,
		// and silence from a dev server means nothing.
		ompdaemon.New(cfg.OmpDaemons, cfg.OmpRoot, since),
		// agy's conversation database says which conversations are subagents
		// and whether each is running, so it needs no idle timeout either.
		agy.New(cfg.AgyRoot, since),
	}
}

// OverflowRoots lists the directories the web server may read truncated tool
// output from. Claude Code and Codex keep those files beside their transcripts,
// while OpenCode keeps them in a tool-output directory beside its database. Only
// that directory is allowed, because the database's own directory also holds
// credentials. omp needs no root at all: it never truncates a tool result to a
// file, and its data directory holds an auth database.
func OverflowRoots(cfg config.Config) []string {
	return []string{
		filepath.Dir(cfg.ClaudeRoot),
		filepath.Dir(cfg.CodexRoot),
		filepath.Join(filepath.Dir(cfg.OpenCodeDB), "tool-output"),
	}
}

// poll drives every provider on a ticker and feeds the hub.
func poll(ctx context.Context, providers []provider.Provider, h *hub.Hub, idx *store.Store, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, p := range providers {
				updates, err := p.Poll()
				if err != nil {
					log.Printf("%s poll: %v", p.Name(), err)
					continue
				}
				for _, u := range updates {
					h.Apply(u)
					idx.Upsert(u.Agent)
				}
			}
		}
	}
}
