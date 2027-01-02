package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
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
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	argv, err := afterDash(cmd, args)
	var cfg claudebridge.Config
	if err == nil {
		cfg, err = claudebridge.Configure(argv, os.Environ())
	}
	if err == nil {
		var settings claudelaunch.ModelRouteSettings
		settings, cfg.Env, err = claudelaunch.PrepareModelRoute(ctx, cfg.Env)
		arg := settings.Inline
		if settings.File != "" {
			defer os.Remove(settings.File)
			arg = settings.File
		}
		if arg != "" {
			cfg.Argv = append(cfg.Argv, "--settings", arg)
		}
	}
	if err == nil {
		cfg.PreparedHarness, err = preparedHarnessFile()
		if cfg.PreparedHarness != nil {
			defer cfg.PreparedHarness.Close()
			if argv[0] != shimwire.ClaudeRuntimeExecutable {
				err = fmt.Errorf("a prepared Claude harness requires %s", shimwire.ClaudeRuntimeExecutable)
			} else if cfg.SessionID != os.Getenv(claudelaunch.SessionVariable) {
				err = fmt.Errorf("the prepared Claude harness does not name the launcher's session")
			}
		}
	}
	if err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		fmt.Fprintln(stderr, claudeBridgeUsage)
		return 2
	}
	const descriptionLimit = "CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH"
	if shimwire.EnvValue(cfg.Env, descriptionLimit) == "" {
		cfg.Env = append(cfg.Env, descriptionLimit+"=65536")
	}
	frames, release, err := ownDescriptor(stdout)
	if err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	defer release()
	cfg.Stdin, cfg.Stdout, cfg.Log = os.Stdin, frames, stderr
	code, err := claudebridge.Run(ctx, cfg)
	if err != nil {
		redact.PrintRefusal(stderr, "legion claude-bridge", err)
		return 1
	}
	return code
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
