package main

import (
	"context"
	"io"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var workerShimGrace = shim.DefaultGrace

func init() {
	programbound.Register(&workerShimGrace)
}

func newWorkerShimCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "worker-shim [flags] -- <omp argv…>",
		Short:  "bridge an agent's Oh My Pi to the daemon's worker stream (the daemon starts it in every pod)",
		Hidden: true,
	}
	given := shim.RegisterFlags(cmd.Flags())
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		return runWorkerShim(ctx, cmd, given, args, stdout, stderr)
	})
	// A tmux pane starts its launcher by this name, because the sudo rule of runtime.tmux.pane_user admits
	// only the command worker-shim.
	cmd.AddCommand(newWorkerShimHostCommand(stdout, stderr), newLauncherCommand(stdout, stderr))
	cmd.AddCommand(newWorkerShimLaunchCommand(shimwire.LaunchSlotSubcommand, "the compiled slot trampoline of a reporting generation (the worker shim starts it)", shim.RunLaunchSlot, stderr))
	cmd.AddCommand(newWorkerShimLaunchCommand(shimwire.LaunchHelperSubcommand, "start one installed helper program in a child user namespace (the installed wrapper runs it)", shim.RunLaunchHelper, stderr))
	return cmd
}

// newWorkerShimLaunchCommand is a hidden subcommand that reads its own arguments.
func newWorkerShimLaunchCommand(name, short string, run func(args []string, stderr io.Writer) int, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:                name,
		Short:              short,
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: clicmd.Runs(func(_ context.Context, args []string) int {
			return run(args, stderr)
		}),
	}
}

func runWorkerShim(ctx context.Context, cmd *cobra.Command, given *shim.Flags, args []string, stdout, stderr io.Writer) int {
	set := shim.Visited(cmd.Flags())
	// The launch report endpoint is close-on-exec before this shim can start anything.
	launch, err := given.BindLaunch(set)
	if err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	defer podLogs(stderr)()
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()

	if err := given.ApplyPathAndDir(set); err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	argv, err := afterDash(cmd, args)
	if err != nil {
		return clicmd.Refuse(cmd, "%v", err)
	}
	cfg, err := given.Config(set, argv, launch)
	if err == nil && given.PodSafety {
		cfg.Env, err = podSafeEnvironment(cfg.Env)
	}
	if err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	cfg.Grace = programbound.Of(&workerShimGrace)
	cfg.Log = redact.Writer(stdout)
	code, err := shim.Run(ctx, cfg)
	if err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	return code
}

func podSafeEnvironment(environ []string) ([]string, error) {
	environ = podsafety.Apply(environ)
	if err := podsafety.EnsureScratch(environ); err != nil {
		return nil, err
	}
	if err := podsafety.EnsureStateHome(environ); err != nil {
		return nil, err
	}
	if err := podsafety.EnsureGhExtensions(environ, podsafety.GhExtensionsDir); err != nil {
		return nil, err
	}
	return environ, nil
}
