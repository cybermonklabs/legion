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
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const claudeBridgeUsage = "usage: legion claude-bridge -- <claude argv…>"

func newClaudeBridgeCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "claude-bridge -- <claude argv…>",
		Short:  "run Claude Code in Oh My Pi's place under worker-shim, for a role worker_backends puts on claude",
		Hidden: true,
	}
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int { return runClaudeBridge(ctx, cmd, args, stdout, stderr) })
	return cmd
}

func runClaudeBridge(ctx context.Context, cmd *cobra.Command, args []string, stdout, stderr io.Writer) int {
	defer podLogs(stderr)()
	if err := becomeNotDumpable(os.Getenv); err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	argv, err := afterDash(cmd, args)
	var cfg claudebridge.Config
	if err == nil {
		cfg, err = claudebridge.Configure(argv, claudelaunch.HoldModelRoute(os.Environ()))
	}
	if err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		fmt.Fprintln(stderr, claudeBridgeUsage)
		return 2
	}
	if err := keepJournalInSessionTable(&cfg); err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	frames, release, err := ownDescriptor(stdout)
	if err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	defer release()
	cfg.Stdin, cfg.Stdout, cfg.Log = os.Stdin, frames, stderr
	cfg.Held = claudeBridgeHeld(cfg, os.Getenv, stderr)
	code, err := claudebridge.Run(ctx, cfg)
	if err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	return code
}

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

func keepJournalInSessionTable(cfg *claudebridge.Config) error {
	path, err := cfg.JournalPath()
	if err != nil {
		return nil
	}
	store, err := ompsessions.OpenJournalStore(cfg.Env, path)
	if err != nil {
		return err
	}
	if store != nil {
		cfg.JournalSink = store
	}
	return nil
}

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
