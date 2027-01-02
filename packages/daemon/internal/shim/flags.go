package shim

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Usage is the worker-shim command line.
const Usage = "legion worker-shim --connect <unix:///path|tcp://host:port|wss://host:port" + transport.Path + "> --boot-token-file <path> [--path <PATH>] [--dir <workspace>] [--provider-env-dir <dir>] [--pod-safety] [--stop-grace <duration>] [--resumed-session <id>] [--warm-codegraph] [--reap-orphans] [--agent-secrets-key-dir <dir> --pod-token-file <path> --agent-secrets-bin <path>] -- <omp argv…>"

// Flags are the worker-shim command's flags. The legion CLI registers them on its command and the
// tests of this package on a FlagSet of their own, so both parse a command line the same way.
type Flags struct {
	Connect, BootTokenFile, ProviderEnvDir, Path, Dir, KeyDir, TokenFile, AgentSecretsBin string
	SessionEvidenceID, ResumedSession                                                     string
	TaskScope, PodSafety                                                                  bool
	WarmCodegraph, ReapOrphans, FreezeWriters                                             bool
	StopGrace                                                                             time.Duration
	Launch                                                                                LaunchFlags
}

// RegisterFlags defines the worker-shim flags on flags.
func RegisterFlags(flags *pflag.FlagSet) *Flags {
	given := &Flags{}
	flags.StringVar(&given.Connect, "connect", "", "the daemon's worker stream: unix:///<path>, tcp://<host>:<port> or wss://<host>:<port>"+transport.Path+" (WSS requires "+transport.CAFileEnv+")")
	flags.StringVar(&given.BootTokenFile, "boot-token-file", "", "the file holding the pane's boot token")
	flags.StringVar(&given.ProviderEnvDir, "provider-env-dir", "", "a directory whose files become NAME=contents in OMP's environment only")
	flags.StringVar(&given.SessionEvidenceID, shimwire.SessionEvidenceFlag, "", "record the appended prompt and raw turn evidence for this native session")
	flags.StringVar(&given.ResumedSession, shimwire.ResumedSessionFlag, "", "the id of the session whose file the command resumes, which the file's name need not hold")
	flags.StringVar(&given.Path, "path", "", "the PATH every process of this shim runs under, set before anything else (a tmux pane's, which the pane's command exports too)")
	flags.StringVar(&given.Dir, "dir", "", "the directory this shim changes to before anything else (a tmux pane's workspace)")
	flags.BoolVar(&given.PodSafety, "pod-safety", false, "start OMP on a pod's baseline (internal/podsafety)")
	flags.DurationVar(&given.StopGrace, "stop-grace", 0, fmt.Sprintf("how long the runtime gives this shim to exit after its stop signal before killing it (a pod's terminationGracePeriodSeconds, which the launcher passes); the agent has %s of it after its SIGTERM, and the wait for an in-flight CodeGraph warm-up stays inside it and is never under %s, so the daemon refuses a worker_stop_timeout_seconds under %d for pods and actors; unset is the daemon's default worker_stop_timeout_seconds", DefaultGrace, MinWarmUpDrain, int(MinStopGrace/time.Second)))
	flags.BoolVar(&given.WarmCodegraph, "warm-codegraph", false, "once Oh My Pi has started, build the CodeGraph index of the workspace LEGION_WORKSPACE names, in the background (a role's shim in an issue pod; never a tmux pane's or the controller's)")
	flags.BoolVar(&given.TaskScope, shimwire.TaskScopeFlag, false, "report when the shim has ended everything in the task process scope")
	flags.BoolVar(&given.ReapOrphans, shimwire.ReapOrphansFlag, false, "become the child subreaper of everything this shim starts and reap their orphans (Linux; a launcher without --roles-dir passes it, since no role-init is above its shim, internal/shim's Config.ReapOrphans)")
	flags.BoolVar(&given.FreezeWriters, shimwire.FreezeWritersFlag, false, "stop every process this shim's worker started before ending the worker (every tmux pane's shim)")
	flags.StringVar(&given.KeyDir, "agent-secrets-key-dir", "", "the pod's tmpfs directory for its agent-secrets key and enrollment id")
	flags.StringVar(&given.TokenFile, "pod-token-file", "", "the projected service-account token for the secrets broker's audience")
	flags.StringVar(&given.AgentSecretsBin, shimwire.AgentSecretsBinFlag, "", "the agent-secrets binary that generates the key and renews the lease")
	given.Launch.register(flags)
	return given
}

// Visited returns the names of the flags the command line set.
func Visited(flags *pflag.FlagSet) map[string]bool {
	set := map[string]bool{}
	flags.Visit(func(f *pflag.Flag) { set[f.Name] = true })
	return set
}

// ApplyPathAndDir sets PATH and enters the workspace that --path and --dir name.
func (f *Flags) ApplyPathAndDir(set map[string]bool) error {
	if set["path"] {
		if f.Path == "" {
			return errors.New("--path is empty: it is the PATH every process of this shim runs under")
		}
		if err := os.Setenv("PATH", f.Path); err != nil {
			return fmt.Errorf("--path could not be set: %w", err)
		}
	}
	if set["dir"] {
		if !filepath.IsAbs(f.Dir) {
			return fmt.Errorf("--dir %q is not an absolute path: it is the directory this shim runs the agent in", f.Dir)
		}
		if err := os.Chdir(f.Dir); err != nil {
			return fmt.Errorf("--dir could not be entered: %w", err)
		}
	}
	return nil
}

// Config builds the shim's configuration from the flags, the wrapped argv after the separator, the
// process environment and the launch that BindLaunch returned, which may be nil.
func (f *Flags) Config(set map[string]bool, argv []string, launch *Launch) (Config, error) {
	if !set["connect"] {
		return Config{}, fmt.Errorf("--connect is required: %s", Usage)
	}
	if !set["boot-token-file"] {
		return Config{}, errors.New("--connect requires --boot-token-file <path>")
	}
	if f.WarmCodegraph && os.Getenv("LEGION_WORKSPACE") == "" {
		return Config{}, errors.New("--warm-codegraph needs LEGION_WORKSPACE, the workspace whose CodeGraph index it builds")
	}
	if set["stop-grace"] && f.StopGrace <= 0 {
		return Config{}, fmt.Errorf("--stop-grace %s is not a positive duration", f.StopGrace)
	}
	if set[shimwire.SessionEvidenceFlag] && f.SessionEvidenceID == "" {
		return Config{}, errors.New("--session-evidence-id requires a native session ID")
	}
	network, address, err := ParseAddress(f.Connect)
	if err != nil {
		return Config{}, err
	}
	if len(argv) == 0 {
		return Config{}, fmt.Errorf("no wrapped command: %s", Usage)
	}
	token, err := ReadBootToken(f.BootTokenFile)
	if err != nil {
		return Config{}, err
	}
	var providerEnv []string
	if set["provider-env-dir"] {
		if providerEnv, err = ReadProviderEnv(f.ProviderEnvDir, os.LookupEnv); err != nil {
			return Config{}, err
		}
	}
	agentSecrets, err := ReadAgentSecretsFlags(set, f.KeyDir, f.TokenFile, f.AgentSecretsBin)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Network:           network,
		Address:           address,
		StreamCAFile:      os.Getenv(transport.CAFileEnv),
		BootToken:         token,
		Argv:              argv,
		Env:               launch.callerEnv(os.Environ()),
		ProviderEnv:       launch.callerEnv(providerEnv),
		AgentSecrets:      agentSecrets,
		StopGrace:         f.StopGrace,
		ReapOrphans:       f.ReapOrphans,
		TaskScope:         f.TaskScope,
		FreezeWriters:     f.FreezeWriters,
		SessionEvidenceID: f.SessionEvidenceID,
		ResumedSession:    f.ResumedSession,
		Launch:            launch,
	}
	if f.WarmCodegraph {
		cfg.WarmCodegraph = workspace.WarmCodegraphIndex
	}
	return cfg, nil
}
