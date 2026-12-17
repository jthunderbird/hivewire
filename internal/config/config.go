// Package config loads hivewire settings from defaults, an optional TOML file,
// and command-line flags (in that order of increasing precedence).
package config

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Notify modes decide when the web UI plays its notification sound. They are
// deliberately not a boolean: "can I see the window right now" has two useful
// answers, and which one is right depends on whether hivewire lives on a second
// monitor or behind an editor.
const (
	NotifyOff       = "off"       // never
	NotifyHidden    = "hidden"    // tab backgrounded, or window minimised
	NotifyUnfocused = "unfocused" // …or simply not the focused window
)

// NotifyModes lists every accepted value of the notify setting.
var NotifyModes = []string{NotifyOff, NotifyHidden, NotifyUnfocused}

// MaxSlots is how many agents can be on screen at once. Both UIs are built
// around a fixed two-by-two grid — two columns split by a draggable gutter,
// each split again by its own — so this is a property of the layout, not a
// preference. Asking for more would not add panes; it would hand agents slots
// that nothing draws, and they would vanish instead of queueing.
const MaxSlots = 4

// Config is the full runtime configuration.
type Config struct {
	Slots       int    `toml:"slots"`
	Web         bool   `toml:"web"`
	TUI         bool   `toml:"tui"`
	Addr        string `toml:"addr"`
	Port        int    `toml:"port"`
	BufferBytes int64  `toml:"buffer_bytes"`
	PollMS      int    `toml:"poll_ms"`
	IdleDoneSec int    `toml:"idle_done_sec"`
	ClaudeRoot  string `toml:"claude_root"`
	CodexRoot   string `toml:"codex_root"`
	OpenCodeDB  string `toml:"opencode_db"`
	OmpRoot     string `toml:"omp_root"`
	AgyRoot     string `toml:"agy_root"`
	OmpDaemons  string `toml:"omp_daemon_root"`
	StateDir    string `toml:"state_dir"`
	LogFile     string `toml:"log_file"`

	// Notify is the default the web UI starts with. A viewer's own choice is
	// kept in their browser and wins over this, so the flag sets the default
	// rather than forcing it — each person on the LAN gets their own setting.
	Notify string `toml:"notify"`

	// Notices are configuration problems worth telling the user about, collected
	// during Load and reported once logging is set up — stderr belongs to the
	// TUI by then, so Load must not write to it itself.
	Notices []string `toml:"-"`
}

// Default returns the built-in configuration.
func Default() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Slots:       4,
		Web:         true,
		TUI:         true,
		Addr:        "0.0.0.0",
		Port:        8787,
		BufferBytes: 8 << 20,
		PollMS:      250,
		IdleDoneSec: 300,
		ClaudeRoot:  filepath.Join(home, ".claude", "projects"),
		CodexRoot:   filepath.Join(home, ".codex", "sessions"),
		OpenCodeDB:  filepath.Join(openCodeDataDir(home), "opencode.db"),
		OmpRoot:     filepath.Join(home, ".omp", "agent", "sessions"),
		AgyRoot:     filepath.Join(home, ".gemini", "antigravity-cli"),
		OmpDaemons:  filepath.Join(home, ".omp", "run", "daemons"),
		StateDir:    filepath.Join(home, ".local", "state", "hivewire"),
		Notify:      NotifyOff,
	}
}

func openCodeDataDir(home string) string {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "opencode")
	}
	return filepath.Join(home, ".local", "share", "opencode")
}

// Path returns the default config file location.
func Path() string {
	if v := os.Getenv("HIVEWIRE_CONFIG"); v != "" {
		return v
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "hivewire", "config.toml")
}

// Load resolves configuration from the config file then the given arguments.
func Load(args []string) (Config, error) {
	cfg := Default()

	cfgPath := Path()
	for i, a := range args {
		if a == "--config" && i+1 < len(args) {
			cfgPath = args[i+1]
		}
	}
	if b, err := os.ReadFile(cfgPath); err == nil {
		if err := toml.Unmarshal(b, &cfg); err != nil {
			return cfg, fmt.Errorf("parse %s: %w", cfgPath, err)
		}
	} else if !os.IsNotExist(err) {
		return cfg, fmt.Errorf("read %s: %w", cfgPath, err)
	}

	fs := flag.NewFlagSet("hivewire", flag.ContinueOnError)
	fs.IntVar(&cfg.Slots, "slots", cfg.Slots, fmt.Sprintf("number of display slots (1-%d)", MaxSlots))
	fs.BoolVar(&cfg.Web, "web", cfg.Web, "serve the web UI")
	fs.BoolVar(&cfg.TUI, "tui", cfg.TUI, "run the terminal UI")
	fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "web bind address")
	fs.IntVar(&cfg.Port, "port", cfg.Port, "web port")
	fs.Int64Var(&cfg.BufferBytes, "buffer-bytes", cfg.BufferBytes, "per-agent ring buffer budget")
	fs.IntVar(&cfg.PollMS, "poll-ms", cfg.PollMS, "transcript poll interval in milliseconds")
	fs.IntVar(&cfg.IdleDoneSec, "idle-done-sec", cfg.IdleDoneSec, "seconds of silence before an agent is assumed finished")
	fs.StringVar(&cfg.ClaudeRoot, "claude-root", cfg.ClaudeRoot, "Claude Code projects directory")
	fs.StringVar(&cfg.CodexRoot, "codex-root", cfg.CodexRoot, "Codex sessions directory")
	fs.StringVar(&cfg.OpenCodeDB, "opencode-db", cfg.OpenCodeDB, "OpenCode SQLite database")
	fs.StringVar(&cfg.OmpRoot, "omp-root", cfg.OmpRoot, "omp sessions directory")
	fs.StringVar(&cfg.AgyRoot, "agy-root", cfg.AgyRoot, "Antigravity CLI (agy) data directory")
	fs.StringVar(&cfg.OmpDaemons, "omp-daemon-root", cfg.OmpDaemons, "omp daemons directory")
	fs.StringVar(&cfg.StateDir, "state-dir", cfg.StateDir, "directory for history index and layout")
	fs.StringVar(&cfg.LogFile, "log-file", cfg.LogFile, "write logs here instead of stderr (required with --tui)")
	fs.StringVar(&cfg.Notify, "notify", cfg.Notify, "web UI notification sound: "+strings.Join(NotifyModes, " | "))
	fs.String("config", cfgPath, "path to config.toml")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if cfg.Slots < 1 {
		cfg.Slots = 1
	}
	if !validNotify(cfg.Notify) {
		cfg.Notices = append(cfg.Notices, fmt.Sprintf(
			"notify=%q is not one of %s; notifications start off",
			cfg.Notify, strings.Join(NotifyModes, ", ")))
		cfg.Notify = NotifyOff
	}
	if cfg.Slots > MaxSlots {
		cfg.Notices = append(cfg.Notices, fmt.Sprintf(
			"slots=%d exceeds the %d panes the layout has; extra agents would be assigned slots nothing draws, so the surplus waits in the pending strip instead",
			cfg.Slots, MaxSlots))
		cfg.Slots = MaxSlots
	}
	return cfg, nil
}

func validNotify(mode string) bool {
	for _, m := range NotifyModes {
		if m == mode {
			return true
		}
	}
	return false
}

// LayoutPath is where TUI pane proportions persist between runs.
func (c Config) LayoutPath() string { return filepath.Join(c.StateDir, "layout.json") }

// IndexPath is where the browsable history index lives.
func (c Config) IndexPath() string { return filepath.Join(c.StateDir, "index.json") }
