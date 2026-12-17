package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const claudeBridgeUsage = "usage: legion claude-bridge -- <claude argv…>"

// newClaudeBridgeCommand is `legion claude-bridge`, which `legion worker-shim` runs in Oh My Pi's
// place for a phase worker whose role runs on Claude Code (`worker_backends`): Oh My Pi's RPC
// frames on its stdin and stdout, Claude Code's stream-json to the `claude -p` after `--`
// (internal/claudebridge). Its own lines and refusals go to stderr, which the pane shows, through
// the URL rule (claudebridge.Run's log, printRefusal); Claude Code's stderr goes there as Claude
// Code writes it, since stderr is handed to it as the file it is. Its exit status is Claude Code's.
// SIGHUP ends it as SIGTERM does: every process of a tmux pane gets it when the pane or its server
// goes, and the bridge's shutdown is what ends Claude Code and removes its inbox.
func newClaudeBridgeCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "claude-bridge -- <claude argv…>",
		Short:  "run Claude Code in Oh My Pi's place under worker-shim, for a role worker_backends puts on claude",
		Hidden: true,
	}
	cmd.RunE = runs(func(ctx context.Context, args []string) int { return runClaudeBridge(ctx, cmd, args, stdout, stderr) })
	return cmd
}

func runClaudeBridge(ctx context.Context, cmd *cobra.Command, args []string, stdout, stderr io.Writer) int {
	defer podLogs(stderr)()
	if err := becomeNotDumpable(os.Getenv); err != nil {
		printRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	argv, err := afterDash(cmd, args)
	var cfg claudebridge.Config
	if err == nil {
		cfg, err = claudebridge.Configure(argv, os.Environ())
	}
	if err != nil {
		printRefusal(stderr, "legion claude-bridge", err)
		fmt.Fprintln(stderr, claudeBridgeUsage)
		return 2
	}
	if err := keepJournalInSessionTable(&cfg); err != nil {
		printRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	frames, release, err := ownDescriptor(stdout)
	if err != nil {
		printRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	defer release()
	cfg.Stdin, cfg.Stdout, cfg.Log = os.Stdin, frames, stderr
	cfg.Held = claudeBridgeHeld(cfg, os.Getenv, stderr)
	code, err := claudebridge.Run(ctx, cfg)
	if err != nil {
		printRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	return code
}

// claudeBridgeHeld is where the bridge reports the Sends it holds: Dispatch, as the bridge's own
// Claude Code session. It is nil, and the bridge reports nothing, where the pane gives the bridge
// no Dispatch or no credential (claudeBridgeHeldClient logs which).
func claudeBridgeHeld(cfg claudebridge.Config, getenv func(string) string, stderr io.Writer) claudebridge.HeldReporter {
	client := claudeBridgeHeldClient(getenv, cfg.SessionID, stderr)
	if client == nil {
		return nil
	}
	return claudebridge.NewHeldReporter(claudebridge.HeldReporterConfig{
		DispatchURL: getenv("DISPATCH_URL"), SessionID: cfg.SessionID, HTTP: client,
		Log: log.New(redact.Writer(stderr), "[claude-bridge] ", 0), Clock: cfg.Clock,
	})
}

// keepJournalInSessionTable gives cfg the launcher's store of its journal where the environment
// keeps the session in Oh My Pi's session table, so a record counts as durable only once that row
// holds it too and a pod whose disk is lost restores it (internal/launcher's claudeKeeper). The
// launcher and the bridge are separate processes, so the store is opened here, where both
// packages are in reach. A store the environment names but cannot key refuses the start rather
// than leave the journal on the pod's disk alone. A journal whose path cannot be resolved gets no
// store: the bridge's own open of it fails the same way, and it hands nothing over unrecorded.
func keepJournalInSessionTable(cfg *claudebridge.Config) error {
	path, err := cfg.JournalPath()
	if err != nil {
		return nil
	}
	store, err := ompsessions.OpenJournalStore(cfg.Env, path)
	if err != nil {
		return err
	}
	// A nil *JournalStore in the interface would read as a sink and panic at its first call.
	if store != nil {
		cfg.JournalSink = store
	}
	return nil
}

// becomeNotDumpable makes the bridge not dumpable where its shim named itself the bridge's parent
// (shimwire.NotDumpableParentVariable), which a microVM pod's shim does for its agent's exec alone
// (shimwire.PreloadedAgentEnv). A microVM guest has no Yama, so a process of the role, Claude Code
// and every command it runs among them, could otherwise act as the bridge through ptrace access to
// it and use its connection to the session database, and the launcher's session peer check refuses
// the bridge's connections while it is dumpable (internal/launcher's requireNotDumpable). The
// preload that makes Oh My Pi so is Bun's, which never runs in a Go program, so the bridge does it
// itself, before anything else and so before its journal store's first connection. It reads the
// flag back and refuses to start, naming what it read, rather than start and have every journal
// batch refused. A named parent that is not this process's leaves it dumpable: such a bridge is no
// shim's direct child, which is the one process the launcher admits. A value that is no pid is
// refused. An exec makes a process dumpable again, so Claude Code, which the bridge execs, is.
func becomeNotDumpable(getenv func(string) string) error {
	named := getenv(shimwire.NotDumpableParentVariable)
	if named == "" {
		return nil
	}
	parent, err := strconv.Atoi(named)
	if err != nil || parent < 1 {
		return fmt.Errorf("%s is %q, not a pid", shimwire.NotDumpableParentVariable, named)
	}
	if parent != os.Getppid() {
		return nil
	}
	dumpable, err := dumpableAfterClearing()
	if err != nil {
		return fmt.Errorf("make the bridge not dumpable before its session connection: %w", err)
	}
	if dumpable != 0 {
		return fmt.Errorf("prctl(PR_GET_DUMPABLE) read %d after prctl(PR_SET_DUMPABLE, 0) in process %d, whose parent %d is its shim,"+
			" so the launcher would refuse its session connection", dumpable, os.Getpid(), parent)
	}
	return nil
}

// ownDescriptor is where the bridge writes its frames to the shim: stdout, and when stdout is a file,
// a close-on-exec duplicate of it on a descriptor of its own, which release closes. Go ends a process
// with SIGPIPE when a write to descriptor 1 or 2 finds no reader, and a pane's shim dies with the
// pane while the bridge still answers Claude Code's last lines; on any other descriptor that write
// fails with EPIPE, which the bridge logs and outlives, so its shutdown still ends Claude Code and
// removes its inbox. release never closes stdout itself.
func ownDescriptor(stdout io.Writer) (frames io.Writer, release func(), err error) {
	file, ok := stdout.(*os.File)
	if !ok {
		return stdout, func() {}, nil
	}
	fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, nil, fmt.Errorf("duplicate %s: %w", file.Name(), err)
	}
	duplicate := os.NewFile(uintptr(fd), file.Name())
	return duplicate, func() { _ = duplicate.Close() }, nil
}
