package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workerShimUsage = "legion worker-shim --connect <unix:///path|tcp://host:port|wss://host:port" + transport.Path + "> --boot-token-file <path> [--path <PATH>] [--dir <workspace>] [--provider-env-dir <dir>] [--pod-safety] [--stop-grace <duration>] [--resumed-session <id>] [--warm-codegraph] [--reap-orphans] [--agent-secrets-key-dir <dir> --pod-token-file <path> --agent-secrets-bin <path>] -- <omp argv…>"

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
	flags := cmd.Flags()
	var given workerShimFlags
	flags.StringVar(&given.connect, "connect", "", "the daemon's worker stream: unix:///<path>, tcp://<host>:<port> or wss://<host>:<port>"+transport.Path+" (WSS requires "+transport.CAFileEnv+")")
	flags.StringVar(&given.bootTokenFile, "boot-token-file", "", "the file holding the pane's boot token")
	flags.StringVar(&given.providerEnvDir, "provider-env-dir", "", "a directory whose files become NAME=contents in OMP's environment only")
	flags.StringVar(&given.sessionEvidenceID, shimwire.SessionEvidenceFlag, "", "record the appended prompt and raw turn evidence for this native session")
	flags.StringVar(&given.resumedSession, shimwire.ResumedSessionFlag, "", "the id of the session whose file the command resumes, which the file's name need not hold")
	flags.StringVar(&given.path, "path", "", "the PATH every process of this shim runs under, set before anything else (a tmux pane's, which the pane's command exports too)")
	flags.StringVar(&given.dir, "dir", "", "the directory this shim changes to before anything else (a tmux pane's workspace)")
	podSafety := flags.Bool("pod-safety", false, "start OMP on a pod's baseline (internal/podsafety)")
	flags.DurationVar(&given.stopGrace, "stop-grace", 0, fmt.Sprintf("how long the runtime gives this shim to exit after its stop signal before killing it (a pod's terminationGracePeriodSeconds, which the launcher passes); the agent has %s of it after its SIGTERM, and the wait for an in-flight CodeGraph warm-up stays inside it and is never under %s, so the daemon refuses a worker_stop_timeout_seconds under %d for pods and actors; unset is the daemon's default worker_stop_timeout_seconds", shim.DefaultGrace, shim.MinWarmUpDrain, int(shim.MinStopGrace/time.Second)))
	flags.BoolVar(&given.warmCodegraph, "warm-codegraph", false, "once Oh My Pi has started, build the CodeGraph index of the workspace LEGION_WORKSPACE names, in the background (a role's shim in an issue pod; never a tmux pane's or the controller's)")
	flags.BoolVar(&given.taskScope, shimwire.TaskScopeFlag, false, "report when the shim has ended everything in the task process scope")
	flags.BoolVar(&given.reapOrphans, shimwire.ReapOrphansFlag, false, "become the child subreaper of everything this shim starts and reap their orphans (Linux; a launcher without --roles-dir passes it, since no role-init is above its shim, internal/shim's Config.ReapOrphans)")
	flags.BoolVar(&given.freezeWriters, shimwire.FreezeWritersFlag, false, "stop every process this shim's worker started before ending the worker (every tmux pane's shim)")
	flags.StringVar(&given.keyDir, "agent-secrets-key-dir", "", "the pod's tmpfs directory for its agent-secrets key and enrollment id")
	flags.StringVar(&given.tokenFile, "pod-token-file", "", "the projected service-account token for the secrets broker's audience")
	flags.StringVar(&given.agentSecretsBin, shimwire.AgentSecretsBinFlag, "", "the agent-secrets binary that generates the key and renews the lease")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		return runWorkerShim(ctx, cmd, given, *podSafety, args, stdout, stderr)
	})
	return cmd
}

func runWorkerShim(ctx context.Context, cmd *cobra.Command, given workerShimFlags, podSafety bool, args []string, stdout, stderr io.Writer) int {
	defer podLogs(stderr)()
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	set := map[string]bool{}
	cmd.Flags().Visit(func(f *pflag.Flag) { set[f.Name] = true })

	if err := applyPathAndDir(set, given); err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	argv, err := afterDash(cmd, args)
	if err != nil {
		return clicmd.Refuse(cmd, "%v", err)
	}
	cfg, err := workerShimConfig(set, given, argv)
	if err == nil && podSafety {
		cfg.Env, err = podSafeEnvironment(cfg.Env)
	}
	if err == nil {
		cfg.PreparedHarness, err = preparedHarnessFile()
		if cfg.PreparedHarness != nil {
			defer cfg.PreparedHarness.Close()
			cfg.HarnessReadyPath = filepath.Join(filepath.Dir(given.bootTokenFile), shimwire.HarnessReadyDir)
		}
	}
	if err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	cfg.Log = redact.Writer(stdout)
	code, err := shim.Run(ctx, cfg)
	if err != nil {
		redact.PrintRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	return code
}

func preparedHarnessFile() (*os.File, error) {
	fd, set := os.LookupEnv(shimwire.PreparedHarnessFDVariable)
	if !set {
		return nil, nil
	}
	if fd != strconv.Itoa(shimwire.PreparedHarnessFD) {
		return nil, errors.New("unexpected prepared harness descriptor")
	}
	file := os.NewFile(shimwire.PreparedHarnessFD, "prepared harness")
	if _, err := file.Stat(); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("read the prepared harness descriptor: %w", err)
	}
	syscall.CloseOnExec(shimwire.PreparedHarnessFD)
	return file, nil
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

type workerShimFlags struct {
	connect, bootTokenFile, providerEnvDir, path, dir, keyDir, tokenFile, agentSecretsBin string
	sessionEvidenceID, resumedSession                                                     string
	taskScope                                                                             bool
	warmCodegraph, reapOrphans, freezeWriters                                             bool
	stopGrace                                                                             time.Duration
}

func applyPathAndDir(set map[string]bool, given workerShimFlags) error {
	if set["path"] {
		if given.path == "" {
			return errors.New("--path is empty: it is the PATH every process of this shim runs under")
		}
		if err := os.Setenv("PATH", given.path); err != nil {
			return fmt.Errorf("--path could not be set: %w", err)
		}
	}
	if set["dir"] {
		if !filepath.IsAbs(given.dir) {
			return fmt.Errorf("--dir %q is not an absolute path: it is the directory this shim runs the agent in", given.dir)
		}
		if err := os.Chdir(given.dir); err != nil {
			return fmt.Errorf("--dir could not be entered: %w", err)
		}
	}
	return nil
}

func workerShimConfig(set map[string]bool, given workerShimFlags, argv []string) (shim.Config, error) {
	if !set["connect"] {
		return shim.Config{}, fmt.Errorf("--connect is required: %s", workerShimUsage)
	}
	if !set["boot-token-file"] {
		return shim.Config{}, errors.New("--connect requires --boot-token-file <path>")
	}
	if given.warmCodegraph && os.Getenv("LEGION_WORKSPACE") == "" {
		return shim.Config{}, errors.New("--warm-codegraph needs LEGION_WORKSPACE, the workspace whose CodeGraph index it builds")
	}
	if set["stop-grace"] && given.stopGrace <= 0 {
		return shim.Config{}, fmt.Errorf("--stop-grace %s is not a positive duration", given.stopGrace)
	}
	if set[shimwire.SessionEvidenceFlag] && given.sessionEvidenceID == "" {
		return shim.Config{}, errors.New("--session-evidence-id requires a native session ID")
	}
	network, address, err := shim.ParseAddress(given.connect)
	if err != nil {
		return shim.Config{}, err
	}
	if len(argv) == 0 {
		return shim.Config{}, fmt.Errorf("no wrapped command: %s", workerShimUsage)
	}
	token, err := shim.ReadBootToken(given.bootTokenFile)
	if err != nil {
		return shim.Config{}, err
	}
	var providerEnv []string
	if set["provider-env-dir"] {
		if providerEnv, err = shim.ReadProviderEnv(given.providerEnvDir, os.LookupEnv); err != nil {
			return shim.Config{}, err
		}
	}
	agentSecrets, err := shim.ReadAgentSecretsFlags(set, given.keyDir, given.tokenFile, given.agentSecretsBin)
	if err != nil {
		return shim.Config{}, err
	}
	cfg := shim.Config{
		Network:           network,
		Address:           address,
		StreamCAFile:      os.Getenv(transport.CAFileEnv),
		BootToken:         token,
		Argv:              argv,
		Env:               os.Environ(),
		ProviderEnv:       providerEnv,
		AgentSecrets:      agentSecrets,
		Grace:             programbound.Of(&workerShimGrace),
		StopGrace:         given.stopGrace,
		ReapOrphans:       given.reapOrphans,
		TaskScope:         given.taskScope,
		FreezeWriters:     given.freezeWriters,
		SessionEvidenceID: given.sessionEvidenceID,
		ResumedSession:    given.resumedSession,
	}
	if given.warmCodegraph {
		cfg.WarmCodegraph = workspace.WarmCodegraphIndex
	}
	return cfg, nil
}
