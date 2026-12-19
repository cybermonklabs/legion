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
	"time"

	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/control"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/statelock"
)

// dispatchRelease is the build the daemon names itself by to Dispatch (`legion-daemon/<release>`,
// daemon.Run): `release`, which `legion version` prints as its version, else `revision`, which it
// prints after `commit`, else none, which the daemon's Dispatch client sends as `(devel)`.
func dispatchRelease() string {
	if release != "" {
		return release
	}
	return revision
}

// start runs a daemon in this process until its context is done.
//
// Every error start writes to stderr passes the URL rule the log's handler applies to every
// record (redact.PrintRefusal).
func start(ctx context.Context, configPath string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(nil)))
	slog.SetDefault(log)

	// The inherited socket is adopted first, before the configuration's key commands run, so none
	// of them inherits its descriptor: from here on only the close-on-exec copy serving it is open.
	inherited, socket, err := adoptListenFD()
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	if inherited != nil {
		// daemon.Run closes it once it stops serving; this close is for a refusal before then, and
		// is a harmless second close after.
		defer func() { _ = inherited.Close() }()
	}
	cfg, err := config.Load(configPath, nil)
	if err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	// Each warning the loader has (config.Config.Warnings) is logged once, here and nowhere
	// further down: daemon.Run logs none of them, so a boot that goes on to serve writes each
	// line once and not twice. They come before any other work this boot does with the
	// configuration — before the team is claimed, which another legion's entry refuses — so a
	// start that never reaches a boot has logged them too, and the lines are the first a reader of
	// the log meets
	// (docs/solutions/envoy/a-setting-another-repositorys-deployment-sets-is-removed-in-two-releases-pr2674.md).
	// The boot goes on: a key another deployment still sets is ignored, never refused.
	for _, warning := range cfg.Warnings {
		log.Warn(warning)
	}
	// legion.yaml always resolves both bind and port, and both must name the inherited socket: the
	// registry entry, the default daemon_url and `legion state --port` all dial them.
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

	// Taking the team is one step, not a read and then a write: two starts released together
	// would both pass a separate check, and the loser's release would delete the winner's entry,
	// leaving that daemon serving with nothing to stop or read it by.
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
	// Only this process's own entry: a daemon that replaced it owns the team now.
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
	if err := daemon.Run(ctx, cfg, log, inherited, dispatchRelease(), paneLegion); err != nil {
		redact.PrintRefusal(stderr, "legion start", err)
		return 1
	}
	return 0
}

// listenFDVariable names the listening TCP socket `legion start` serves its API on in place of
// binding legion.yaml's bind and port: a test harness opens it on port 0 and holds it until the
// daemon serves, so no other program takes the port in between. `legion config check`
// binds nothing and never reads it.
const listenFDVariable = "LEGION_LISTEN_FD"

// adoptListenFD is the listener serving the socket LEGION_LISTEN_FD names, with what Inspect found
// of it, or nil when the variable is unset. Adopt closes the inherited descriptor whether it serves
// or not; a descriptor Inspect refuses is left as it was, for the refused start's exit to close.
// The variable is unset once the socket is adopted: its descriptor number no longer names it, and
// every process the daemon starts, its panes among them, inherits the daemon's environment.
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
