package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const workerShimUsage = "legion worker-shim --connect <unix:///path|tcp://host:port> --boot-token-file <path> [--path <PATH>] [--dir <workspace>] [--provider-env-dir <dir>] [--pod-safety] [--reap-orphans] [--agent-secrets-key-dir <dir> --pod-token-file <path> --agent-secrets-bin <path> [--github-forwarder <file>]] -- <omp argv…>"

// workerShimGrace is how long the shim gives a SIGTERMed agent before it kills it:
// shim.DefaultGrace, half the daemon's default worker_stop_timeout_seconds. It is a variable so
// that this package's tests can give it their own deadline (programbound): a stand-in agent a
// loaded machine makes slow to act on its SIGTERM is not killed at 5 s.
var workerShimGrace = shim.DefaultGrace

func init() {
	programbound.Register(&workerShimGrace)
}

// newWorkerShimCommand is `legion worker-shim`, the command a runtime puts in front of every phase
// worker's OMP: it dials the daemon's worker stream, and bridges OMP to it once acked. Its lines
// go to stdout, which is what the pane shows, through the URL rule (redact.Writer), and so do its
// refusals of a configuration on stderr (printRefusal); its exit status is OMP's. With
// --pod-safety, which the Sandbox runtime passes and a tmux pane never does, OMP starts on the
// pod's baseline
// (podsafety.Apply: the two variables that place a pod's sessions, each set where the pod leaves
// it unset, and nothing else — Legion writes no settings overlay of its own, so PI_CONFIG_FILES
// rides through as the runtime composed it and nothing of a repository's settings is held off),
// with the scratch
// directories the runtime told this role to write under made (podsafety.EnsureScratch), Oh My
// Pi's profile directory made under the role's XDG_STATE_HOME (podsafety.EnsureStateHome) and the
// image's gh extensions linked where gh reads them (podsafety.EnsureGhExtensions). It builds no
// CodeGraph index: the issue's workspace, where it starts, holds no file, and each session's copy
// gets its index from its own `legion working-copy`.
//
// Before the wrapped process is started, and before any frame the daemon sends is read, the shim
// reads the pod's shared public leak check where its own environment carries the pin the worker
// image sets and the deployment's checker the runtime tells a role of a deployment that runs one
// (leakguard.Installed, shim's spawnOnce). The daemon reads the check and pushes it to the pod's
// launcher, which installs it once for the pod before any role starts; the shim installs
// nothing. The runtime tells every role of the pod that installed check as PUBLIC_LEAK_CHECK, and
// where the environment names none the shim names the install itself. A role whose install is
// absent or of another tag fails its launch rather than running an agent whose every write path
// would refuse. On a tmux pane there is no pin, and under a deployment that runs no shared leak
// check no checker, and nothing is read.
func newWorkerShimCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "worker-shim [flags] -- <omp argv…>",
		Short:  "bridge an agent's Oh My Pi to the daemon's worker stream (the daemon starts it in every pod)",
		Hidden: true,
	}
	flags := cmd.Flags()
	var given workerShimFlags
	flags.StringVar(&given.connect, "connect", "", "the daemon's worker stream: unix:///<path> or tcp://<host>:<port>")
	flags.StringVar(&given.bootTokenFile, "boot-token-file", "", "the file holding the pane's boot token")
	flags.StringVar(&given.providerEnvDir, "provider-env-dir", "", "a directory whose files become NAME=contents in OMP's environment only")
	flags.StringVar(&given.path, "path", "", "the PATH every process of this shim runs under, set before anything else (a tmux pane's, which the pane's command exports too)")
	flags.StringVar(&given.dir, "dir", "", "the directory this shim changes to before anything else (a tmux pane's workspace)")
	podSafety := flags.Bool("pod-safety", false, "start OMP on a pod's baseline (internal/podsafety)")
	flags.BoolVar(&given.reapOrphans, shimwire.ReapOrphansFlag, false, "become the child subreaper of everything this shim starts and reap their orphans (Linux; the controller pod's launcher passes it when no role-init is above the shim, internal/shim's Config.ReapOrphans)")
	flags.StringVar(&given.keyDir, "agent-secrets-key-dir", "", "the pod's tmpfs directory for its agent-secrets key and enrollment id")
	flags.StringVar(&given.tokenFile, "pod-token-file", "", "the projected service-account token for the secrets broker's audience")
	flags.StringVar(&given.agentSecretsBin, shimwire.AgentSecretsBinFlag, "", "the agent-secrets binary that generates the key and renews the lease")
	flags.StringVar(&given.githubForwarder, "github-forwarder", "", "a file holding the JSON list of the role's `legion forwarder` flags, which the shim runs once the role's key exists (needs the agent-secrets flags)")
	// The release before passed every pod role's shim --stop-grace <grace>, and every role but the
	// controller --warm-codegraph, for the CodeGraph warm-up this shim no longer runs. A pod keeps
	// its image for its life, so after a rollback a live pod's shim, this binary, meets a daemon of
	// that release: both flags are accepted, hidden, and ignored rather than refused, which would
	// fail every launch of that daemon. Starting is not all its role needs. That daemon tells it no
	// LEGION_AGENT, which the shim reads as that release's launch and checks the issue's workspace
	// out whole for (internal/shim's checkOutForReleaseBefore), and which `legion working-copy`
	// reads as that release's command (workspace.ProvisionShared), so the role works the copies
	// every session of that release shared.
	flags.Duration("stop-grace", 0, "ignored: the release before's grace for the CodeGraph warm-up")
	flags.Bool("warm-codegraph", false, "ignored: the release before's CodeGraph warm-up of the issue's workspace")
	for _, name := range []string{"stop-grace", "warm-codegraph"} {
		if err := flags.MarkHidden(name); err != nil {
			panic(err)
		}
	}
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		return runWorkerShim(ctx, cmd, given, *podSafety, args, stdout, stderr)
	})
	// `legion worker-shim host <op>`, the pane user's helper, which shares this command's name
	// because the operator's sudo rule names one command of the daemon's binary and no more
	// (worker_shim_host.go). A pane's own shim names no op, and cobra reads a word before the
	// `--` that ends this command's flags as a subcommand, of which the shim's own call has none.
	cmd.AddCommand(newWorkerShimHostCommand(stdout, stderr))
	return cmd
}

func runWorkerShim(ctx context.Context, cmd *cobra.Command, given workerShimFlags, podSafety bool, args []string, stdout, stderr io.Writer) int {
	// The shim's own lines pass the URL rule (podLogs here, cfg.Log below). Oh My Pi's stderr
	// and agent-secrets' output go to this process's own os.Stderr, which internal/shim hands
	// them itself, outside the rule: Oh My Pi's stderr stays the pane's file.
	defer podLogs(stderr)()
	// SIGHUP stops this shim as SIGTERM does: tmux's kill-pane gives every process of the pane
	// the hangup, and it is the only signal this process gets under that runtime — the daemon
	// ends a pane with its shutdown frame and then kills the pane, never signalling the shim
	// (internal/runtime/tmux's stop). The shim's own end is what ends the agent and the git and
	// jj it has running, each of which sits in a process group of its own the pane's signal does
	// not reach (internal/procgroup, internal/shim's Run), so a shim killed outright by the
	// hangup's default action would leave a save's jj running against the
	// issue's shared clone for the rest of its budget. It is armed here and in `legion
	// claude-bridge` alone, never in main's shared context: `legion gh` reads
	// signal.Ignored(syscall.SIGHUP) to leave a nohuped gh alone (gh.go), and arming the signal
	// for every subcommand would un-ignore it there.
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	set := map[string]bool{}
	cmd.Flags().Visit(func(f *pflag.Flag) { set[f.Name] = true })

	if err := applyPathAndDir(set, given); err != nil {
		printRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	argv, err := afterDash(cmd, args)
	if err != nil {
		return refuse(cmd, "%v", err)
	}
	cfg, err := workerShimConfig(set, given, argv)
	if err == nil && podSafety {
		cfg.Env, err = podSafeEnvironment(cfg.Env)
	}
	if err != nil {
		printRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	cfg.Log = redact.Writer(stdout)
	code, err := shim.Run(ctx, cfg)
	if err != nil {
		printRefusal(stderr, "legion worker-shim", err)
		return 1
	}
	return code
}

// podSafeEnvironment is environ on the pod's baseline: PI_CONFIG_DIR and OMP_SESSION_STORAGE set
// where environ leaves them unset, and no overlay of Legion's own, since it writes none;
// then the directories environ's TMPDIR, cache and data homes and Go and bun caches name, which
// are the issue's shared scratch and its shared Go caches, none of which anything else makes — a
// role told a temporary directory nothing created cannot run — and Oh My Pi's profile directory
// under the XDG_STATE_HOME the runtime names for this role, the one directory of the set that is
// this role's alone, without which Oh My Pi would not read the variable and its browser broker's
// lock would be the name every role of the pod takes; then the image's gh extensions linked into
// gh's extension directory under the data home, where gh reads them and nothing else puts them
// (podsafety.EnsureGhExtensions). A directory or link that cannot be made is a refusal to start,
// naming it, as a providers key that cannot be read is.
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

// workerShimFlags are the command's flag values, as parsed, apart from --pod-safety, which
// runWorkerShim applies to the environment once the configuration holds, and --path and --dir,
// which it applies to this process before it reads anything (applyPathAndDir).
type workerShimFlags struct {
	connect, bootTokenFile, providerEnvDir, path, dir, keyDir, tokenFile, agentSecretsBin, githubForwarder string
	reapOrphans                                                                                            bool
}

// applyPathAndDir is --path and --dir, the two flags the tmux runtime starts a pane's shim with,
// applied before this command reads a file, dials anything or spawns the agent: the shim's own
// reads, the environment the agent is given (shim.Config.Env, this process's own) and every
// child of the agent then hold both. The pane's command exports the same PATH for the pane's
// shell, and the flag sets it again inside the shim because a switch to the pane's own Unix user
// replaces it with sudo's secure_path; --dir stands in place of the `cd` that command used to
// make, so the directory is changed by the process that runs as the pane's user.
//
// Both are optional: the Sandbox runtime's launcher passes neither, and a role in a pod keeps
// the PATH and the working directory its image and its launcher give it.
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

// workerShimConfig is every refusal the command makes once --path and --dir have been applied
// (applyPathAndDir), each before anything is dialled or
// spawned and each naming the flag or path at fault (worker-shim.ts:630-676). `set` is which
// flags were given: a flag given an empty value is refused by its reader, not taken as absent.
func workerShimConfig(set map[string]bool, given workerShimFlags, argv []string) (shim.Config, error) {
	if !set["connect"] {
		return shim.Config{}, fmt.Errorf("--connect is required: %s", workerShimUsage)
	}
	if !set["boot-token-file"] {
		return shim.Config{}, errors.New("--connect requires --boot-token-file <path>")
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
	var forwarder []string
	if set["github-forwarder"] {
		if agentSecrets == nil {
			return shim.Config{}, errors.New("--github-forwarder needs --agent-secrets-key-dir, --pod-token-file and --agent-secrets-bin: the forwarder asks for its grant with the role's key")
		}
		if forwarder, err = readForwarderArgs(given.githubForwarder); err != nil {
			return shim.Config{}, err
		}
	}
	cfg := shim.Config{
		Network:         network,
		Address:         address,
		BootToken:       token,
		Argv:            argv,
		Env:             os.Environ(),
		ProviderEnv:     providerEnv,
		AgentSecrets:    agentSecrets,
		GitHubForwarder: forwarder,
		Grace:           programbound.Of(&workerShimGrace),
		ReapOrphans:     given.reapOrphans,
		// A tmux pane, which names its directory, has no role-init above it to remove its session's
		// working copies once the role ends (internal/launcher's removeSessionCopies): its shim does.
		RemoveOwnCopies: set["dir"],
	}
	return cfg, nil
}

// readForwarderArgs is the role's forwarder's argv: this `legion` and `forwarder`, then the flags
// the file at path holds as a JSON list of strings, which the daemon writes into the generation's
// private directory (internal/runtime/sandbox's launcherCommand). A file that cannot be read, or
// holds no such list, is a refusal naming the path.
func readForwarderArgs(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--github-forwarder %s: %w", path, err)
	}
	var flags []string
	if err := json.Unmarshal(data, &flags); err != nil || len(flags) == 0 {
		return nil, fmt.Errorf("--github-forwarder %s holds no JSON list of the forwarder's flags", path)
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("--github-forwarder: find this legion executable: %w", err)
	}
	return append([]string{self, shimwire.ForwarderCommand}, flags...), nil
}
