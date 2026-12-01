// Command hivewire streams live Claude Code, Codex, OpenCode, omp and Claude
// Code background Bash task activity into a terminal UI and a LAN-reachable
// web page, four panes at a time.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jthunderbird/hivewire/internal/config"
	"github.com/jthunderbird/hivewire/internal/provider"
	"github.com/jthunderbird/hivewire/internal/tui"
	"github.com/jthunderbird/hivewire/service"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "hivewire:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return err
	}

	// Stderr belongs to the TUI once it starts, so logs go to a file instead.
	logPath := cfg.LogFile
	if logPath == "" && cfg.TUI {
		logPath = filepath.Join(cfg.StateDir, "hivewire.log")
	}
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return fmt.Errorf("open log: %w", err)
		}
		defer f.Close()
		log.SetOutput(f)
	}
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("hivewire ")
	for _, n := range cfg.Notices {
		log.Printf("config: %s", n)
		if !cfg.TUI {
			fmt.Fprintln(os.Stderr, "hivewire config:", n)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := service.StartConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer svc.Close()
	h := svc.Hub

	webURL := ""
	if cfg.Web {
		addr := net.JoinHostPort(cfg.Addr, fmt.Sprint(cfg.Port))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		httpSrv := &http.Server{Handler: svc.Handler()}
		go func() {
			if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
				log.Printf("web server: %v", err)
			}
		}()
		defer httpSrv.Close()

		webURL = fmt.Sprintf("http://%s/", hostForURL(cfg.Addr, cfg.Port))
		banner := fmt.Sprintf("web UI on http://%s/  (unauthenticated, reachable from the LAN)", addr)
		log.Print(banner)
		if !cfg.TUI {
			fmt.Println("hivewire:", banner)
		}
	}

	if cfg.TUI {
		m := tui.New(h, cfg.LayoutPath(), webURL)
		defer m.Close()
		p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithContext(ctx))
		if _, err := p.Run(); err != nil {
			return err
		}
		return nil
	}

	if !cfg.Web {
		return fmt.Errorf("both --tui and --web are disabled; nothing to do")
	}
	<-ctx.Done()
	return nil
}

// hostForURL turns a bind address into something a human can paste. A wildcard
// bind is reported as this machine's LAN address where one can be found.
func hostForURL(addr string, port int) string {
	if addr != "0.0.0.0" && addr != "" && addr != "::" {
		return net.JoinHostPort(addr, fmt.Sprint(port))
	}
	host := "localhost"
	if ifaces, err := net.InterfaceAddrs(); err == nil {
		for _, a := range ifaces {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.IsLoopback() || ipnet.IP.To4() == nil {
				continue
			}
			host = ipnet.IP.String()
			break
		}
	}
	return net.JoinHostPort(host, fmt.Sprint(port))
}

// providersFor and overflowRoots are kept as thin aliases for the tests.
func providersFor(cfg config.Config, idle time.Duration, since time.Time) []provider.Provider {
	return service.Providers(cfg, idle, since)
}

func overflowRoots(cfg config.Config) []string { return service.OverflowRoots(cfg) }
