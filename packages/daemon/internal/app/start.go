package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clikit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/control"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/registry"
	"github.com/cybermonklabs/legion/packages/daemon/internal/statelock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/listenfd"
)

func dispatchRelease() string {
	if release != "" {
		return release
	}
	return revision
}

func start(ctx context.Context, configPath string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(nil)))
	slog.SetDefault(log)

	inherited, socket, err := adoptListenFD()
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	if inherited != nil {
		defer func() { _ = inherited.Close() }()
	}
	cfg, err := config.Load(configPath, nil)
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	for _, warning := range cfg.Warnings {
		log.Warn(warning)
	}
	if inherited != nil {
		bind := listenfd.Setting{Name: "bind", Value: cfg.Bind, Set: true}
		port := listenfd.Setting{Name: "port", Value: strconv.Itoa(cfg.Port), Set: true}
		if err := socket.CheckAgainst(bind, port); err != nil {
			redact.PrintRefusal(stderr, "legion start: "+configPath, err)
			return 1
		}
	}
	applyLinkedPlugins(&cfg)
	cfg.Revision = revision
	absoluteConfig, err := filepath.Abs(configPath)
	if err != nil {
		redact.PrintRefusal(stderr, "legion start: resolve "+configPath, err)
		return 1
	}
	processStart, err := registry.ProcessStart(os.Getpid())
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	lock, err := statelock.Acquire(cfg.StateDir, statelock.Holder{PID: os.Getpid(), ProcessStart: processStart, Project: cfg.Project})
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	defer func() {
		if err := lock.Release(); err != nil {
			redact.PrintRefusal(stderr, "legion start: release state lock", err)
		}
	}()
	legions, err := registry.UserPath()
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}

	held, claimed, err := registry.Claim(legions, registry.Entry{
		Team:         cfg.Project,
		ConfigPath:   absoluteConfig,
		PID:          os.Getpid(),
		Port:         cfg.Port,
		Bind:         cfg.Bind,
		StateDir:     cfg.StateDir,
		StartedAt:    time.Now().UTC(),
		ProcessStart: processStart,
		Control:      filepath.Join(cfg.StateDir, control.SocketName),
		Revision:     revision,
	})
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	if !claimed {
		_, _ = fmt.Fprintf(stderr, "legion start: %s is already running (pid %d)\n", cfg.Project, held.PID)
		return 1
	}
	defer func() {
		if err := registry.RemoveIf(legions, held); err != nil {
			redact.PrintRefusal(stderr, "legion start", err)
		}
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	id := control.Identity{Project: cfg.Project, PID: os.Getpid(), ProcessStart: processStart, StateDir: cfg.StateDir, Revision: revision}
	server, err := control.Listen(cfg.StateDir, id, func() {
		log.Info("control stop requested")
		cancel()
	})
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	defer func() {
		if err := server.Close(); err != nil {
			redact.PrintRefusal(stderr, "legion start: close control endpoint", err)
		}
	}()
	executable, err := os.Executable()
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	log.Info("legiond holds its state directory", "binary", filepath.Base(executable), "revision", revision, "state_dir", cfg.StateDir, "lock", filepath.Join(cfg.StateDir, statelock.FileName), "control", filepath.Join(cfg.StateDir, control.SocketName))

	paneLegion := ""
	if cfg.Runtime.Name == "tmux" {
		paneLegion, err = clikit.Sibling("legion")
		if err != nil {
			redact.PrintRefusal(stderr, "legion start: resolve pane executable", err)
			return 1
		}
	}
	eventline.Start(eventline.Daemon, cfg.Project)
	err = runDaemon(ctx, cfg, log, inherited, dispatchRelease(), paneLegion, startLines.Begin)
	startLines.StopLog()
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	return 0
}

const stopGrace = 30 * time.Second

var (
	runDaemon  = daemon.Run
	startLines eventline.StopWindow
)

func killAfterSIGTERM(signals context.Context, grace time.Duration) func(arrived time.Time) time.Time {
	return func(arrived time.Time) time.Time {
		if cause := context.Cause(signals); cause != nil && cause.Error() == syscall.SIGTERM.String()+" signal received" {
			return arrived.Add(grace)
		}
		return time.Time{}
	}
}

const listenFDVariable = "LEGION_LISTEN_FD"

func adoptListenFD() (net.Listener, listenfd.Socket, error) {
	value, set := os.LookupEnv(listenFDVariable)
	if !set {
		return nil, listenfd.Socket{}, nil
	}
	socket, err := listenfd.Inspect(listenFDVariable, value)
	if err != nil {
		return nil, listenfd.Socket{}, err
	}
	listener, err := listenfd.Adopt(socket)
	if err != nil {
		return nil, listenfd.Socket{}, err
	}
	if err := os.Unsetenv(listenFDVariable); err != nil {
		_ = listener.Close()
		return nil, listenfd.Socket{}, fmt.Errorf("unset %s once its socket is adopted: %w", listenFDVariable, err)
	}
	return listener, socket, nil
}
