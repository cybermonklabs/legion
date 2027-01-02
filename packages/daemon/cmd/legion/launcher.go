package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

var actorTerms = catchActorTerms(os.Args[1:])

func catchActorTerms(args []string) chan os.Signal {
	if !actorLauncher(args) {
		return nil
	}
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	return terms
}

func releaseActorTerms(ctx context.Context, terms chan os.Signal) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
	signal.Stop(terms)
	ctx, cancel := context.WithCancel(ctx)
	select {
	case <-terms:
		cancel()
	default:
	}
	return ctx, func() {
		cancel()
		stop()
	}
}

var beforeLauncherRun = func() {}

func newLauncherCommand(stdout, stderr io.Writer) *cobra.Command {
	return newLauncherCommandRunning(stdout, stderr, actorTerms, func(ctx context.Context, cfg launcher.Config) error {
		defer podLogs(stderr)()
		beforeLauncherRun()
		running, stop := signal.NotifyContext(ctx, syscall.SIGHUP, syscall.SIGQUIT)
		defer stop()
		err := launcher.Run(running, cfg)
		if running.Err() != nil {
			return nil
		}
		return err
	})
}

func newLauncherCommandRunning(stdout, stderr io.Writer, terms chan os.Signal, run func(context.Context, launcher.Config) error) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "launcher --connect <tcp://host:port|unix:///path|wss://host:port" + transport.Path + "> (--sandbox <name> [--pod-uid <uid>] | --actor --actor-token-url <https://host[:port]> [--actor-metadata <dir>] [--actor-token-ca-file <path>] [--docker]) [--stop-grace <duration>] [--workspace <dir> | --pool] [--test-postgres [--test-postgres-disk]] [--microvm [--metadata-workload-pool <project>.svc.id.goog --metadata-identity-provider <url> [--metadata-service-account <email>]]] [--session-instance <project:region:instance> --session-database <name> --session-user <login> [--session-impersonate-service-account <email> [--session-writer-audience <audience>]]] (--roles-dir <dir> [--role <role>…] | --token-file <path> --role <role> (--private-dir <dir> | --reap-orphans [--private-dir <dir>])); --actor takes --roles-dir and no --role, --workspace or --pool",
		Short:  "PID 1 of an issue pod's roles container or the controller's pod: starts and stops each role's worker-shim on the daemon's command",
		Hidden: true,
	}
	clicmd.WordFirst(cmd)
	flags := cmd.Flags()
	connect := flags.String("connect", "", "daemon worker stream: tcp://host:port, unix:///path or wss://host:port"+transport.Path+" (WSS requires "+transport.CAFileEnv+")")
	tokenFile := flags.String("token-file", "", "without --roles-dir: the launcher token file of the one role")
	sandbox := flags.String("sandbox", "", "the issue Sandbox name")
	roles := flags.StringArray("role", nil, "a role this launcher serves; repeated with --roles-dir for an issue pod's roles")
	rolesDir := flags.String("roles-dir", "", "a pod's container-level per-slot root: each slot's launcher token, gh bundle and private and state directories under <dir>/<slot>, a slot being named for the agent that runs in it; its broker keys are in <dir>/.broker-keys/<slot>, the controller's in <dir>/controller/agent-secrets")
	podUID := flags.String("pod-uid", os.Getenv("POD_UID"), "the current Kubernetes pod UID (POD_UID by default)")
	privateDir := flags.String("private-dir", "", "without --roles-dir: a memory-backed directory for each generation's credentials; with --reap-orphans, a temporary directory that ends with the launcher when unset")
	stopGrace := flags.Duration("stop-grace", 0, "container shutdown grace (30s when unset)")
	reapOrphans := flags.Bool(shimwire.ReapOrphansFlag, false, "with --token-file, outside a container: adopt every orphan of what this launcher starts, and end every process below it with the agent run (Linux)")
	workspace := flags.String(launcher.WorkspaceFlag, "", "the issue's workspace the launcher reads and whose clone it sweeps, an absolute path, for a pod whose container works outside it (a virtual workspace); the launcher's own working directory when unset")
	pool := flags.Bool(launcher.PoolFlag, false, "a warm pod's launcher, with --roles-dir: it says hello with the pod's pool token and serves no role until the daemon adopts the pod for an issue, sending the issue's secrets and workspace, which it writes before it provisions the workspace and starts its roles")
	sessionInstance := flags.String("session-instance", "", "the Cloud SQL instance holding the session database: project:region:instance")
	sessionDatabase := flags.String("session-database", "", "the session database in that instance")
	sessionUser := flags.String("session-user", "", "the IAM login this pod signs in to the session database as")
	sessionAccount := flags.String("session-impersonate-service-account", "", "the Google service account the session proxy impersonates and signs in as, with this pod's own credentials or, with --session-writer-audience, with the launcher's writer token; optional, and given only with the three other session flags")
	sessionWriterAudience := flags.String("session-writer-audience", "", "the audience of the session writer token that only this launcher reads, a workload identity provider's full resource name: the session proxy exchanges that token to impersonate the service account, in place of this pod's own credentials, and admits only this launcher and the generation's agent; optional, and given only with the four other session flags and --roles-dir")
	testPostgres := flags.Bool("test-postgres", false, "serve the pod's own PostgreSQL for tests from the worker image's legion-testpg, before any role starts and again whenever its postmaster exits (an issue pod's container, with --roles-dir)")
	testPostgresDisk := flags.Bool("test-postgres-disk", false, "the test database's directory is a disk of its own (runtime.kubernetes.test_postgres_disk), whose free bytes are the cluster's alone; given only with --test-postgres")
	microVM := flags.Bool(launcher.MicroVMFlag, false, launcher.MicroVMFlagUsage)
	metadataPool := flags.String("metadata-workload-pool", "", "serve the pod-local metadata endpoint of a microVM pod's container, with --microvm, for this Workload Identity pool, <project>.svc.id.goog, given with --metadata-identity-provider")
	metadataProvider := flags.String("metadata-identity-provider", "", "the cluster's identity provider the metadata endpoint exchanges the pod's ServiceAccount token with: https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>")
	metadataAccount := flags.String("metadata-service-account", "", "Google service account email for the pod-local metadata endpoint to impersonate")
	actor := flags.Bool(launcher.ActorFlag, false, "PID 1 of an Agent Substrate actor, with --roles-dir: it reads the actor's name and UID from --"+launcher.ActorMetadataFlag+" in place of --sandbox and --pod-uid, says hello with the actor token from --"+launcher.ActorTokenURLFlag+", takes its roles and workspace from the daemon's adoption, and reports SIGTERM to the daemon as a drain while its roles keep running; SIGINT stops it")
	actorMetadata := flags.String(launcher.ActorMetadataFlag, launcher.DefaultActorMetadataDir, "with --"+launcher.ActorFlag+": the directory of the actor's SystemInfo files actor-name and actor-uid")
	actorTokenURL := flags.String(launcher.ActorTokenURLFlag, "", "with --"+launcher.ActorFlag+": the https origin of the token route, whose "+launcher.ActorTokenPath+" answers the actor token for the launcher audience")
	actorTokenCAFile := flags.String(launcher.ActorTokenCAFileFlag, "", "with --"+launcher.ActorFlag+": the PEM bundle the token route's TLS is trusted by (the system's roots when unset)")
	docker := flags.Bool(launcher.DockerFlag, false, launcher.DockerFlagUsage)
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		cfg := launcher.Config{
			Connect: *connect, Sandbox: *sandbox, PodUID: *podUID, StopGrace: *stopGrace,
			StreamCAFile: os.Getenv(transport.CAFileEnv),
			Stdout:       stdout, Stderr: stderr, MicroVM: *microVM, Workspace: *workspace, Pool: *pool,
			TestPostgresDisk: *testPostgresDisk, DispatchContract: api.DaemonAPIVersion(),
			SessionDatabase: ompsessions.Database{
				Instance: *sessionInstance, Name: *sessionDatabase, User: *sessionUser, ImpersonateServiceAccount: *sessionAccount,
				WriterAudience: *sessionWriterAudience,
			},
		}
		cfg.ProbeAddress = os.Getenv(launcher.ProbeAddressVariable)
		_ = os.Unsetenv(launcher.ProbeAddressVariable)
		if flags.Changed("metadata-service-account") && *metadataAccount == "" {
			fmt.Fprintln(stderr, "launcher: --metadata-service-account requires a Google service account email")
			return 2
		}
		if *metadataPool != "" || *metadataProvider != "" || *metadataAccount != "" {
			cfg.Metadata = &launcher.MetadataConfig{WorkloadPool: *metadataPool, IdentityProvider: *metadataProvider, ServiceAccount: *metadataAccount}
		}
		if *actor {
			for _, name := range []string{"sandbox", "pod-uid", "token-file", "private-dir", "role", launcher.PoolFlag, launcher.WorkspaceFlag, shimwire.ReapOrphansFlag} {
				if flags.Changed(name) {
					fmt.Fprintf(stderr, "launcher: --%s is not an actor's: an actor's launcher reads its name and UID from --%s, and the daemon's adoption names its roles and workspace\n", name, launcher.ActorMetadataFlag)
					return 2
				}
			}
			if *rolesDir == "" {
				fmt.Fprintln(stderr, "launcher: --"+launcher.ActorFlag+" runs the roles-dir form: it needs --roles-dir")
				return 2
			}
			cfg.Sandbox, cfg.PodUID = "", ""
			cfg.Actor, cfg.ActorMetadata, cfg.ActorTokenURL, cfg.ActorTokenCAFile = true, *actorMetadata, *actorTokenURL, *actorTokenCAFile
			cfg.Docker = *docker
			cfg.Terms = terms
		} else {
			for _, name := range []string{launcher.ActorMetadataFlag, launcher.ActorTokenURLFlag, launcher.ActorTokenCAFileFlag, launcher.DockerFlag} {
				if flags.Changed(name) {
					fmt.Fprintf(stderr, "launcher: --%s is an actor's: it needs --%s\n", name, launcher.ActorFlag)
					return 2
				}
			}
			if terms != nil {
				var stop context.CancelFunc
				ctx, stop = releaseActorTerms(ctx, terms)
				defer stop()
			}
		}
		if *rolesDir != "" {
			cfg.RolesDir, cfg.Roles, cfg.TestPostgres = *rolesDir, *roles, *testPostgres
			if *tokenFile != "" || *privateDir != "" {
				fmt.Fprintln(stderr, "launcher: --roles-dir holds every role's own launcher token and private directory: no --token-file or --private-dir")
				return 2
			}
		} else if *testPostgres {
			fmt.Fprintln(stderr, "launcher: --test-postgres is an issue pod's container: it needs --roles-dir")
			return 2
		} else {
			if len(*roles) > 1 {
				fmt.Fprintln(stderr, "launcher: several roles need --roles-dir, which holds each one's own token and private directory")
				return 2
			}
			if len(*roles) == 1 {
				cfg.Role = (*roles)[0]
			}
			token, err := os.ReadFile(*tokenFile)
			if err != nil {
				redact.PrintRefusal(stderr, "launcher", fmt.Errorf("token file %s: %w", *tokenFile, err))
				return 1
			}
			cfg.Token, cfg.PrivateDir, cfg.ReapOrphans = strings.TrimSpace(string(token)), *privateDir, *reapOrphans
			if *reapOrphans {
				cfg.PaneDispatch = paneDispatch
			}
			if *reapOrphans && *privateDir == "" {
				own, err := os.MkdirTemp("", "legion-launcher-")
				if err != nil {
					fmt.Fprintln(stderr, err)
					return 1
				}
				defer func() { _ = os.RemoveAll(own) }()
				cfg.PrivateDir = own
			}
		}
		if err := run(ctx, cfg); err != nil && ctx.Err() == nil {
			fmt.Fprintln(stderr, redact.URLCredentials(err.Error()))
			return 1
		}
		return 0
	})
	cmd.AddCommand(newRoleInitCommand(stdout, stderr), newVolumeTrimDeleteCommand(stdout, stderr), newWorkspaceReadCommand(stdout, stderr), newPackRefsCommand(stdout, stderr), newWatchmanCommand(stdout, stderr), newDockerdCommand(stderr))
	return cmd
}

// paneDispatch is Dispatch with the one login that the environment of a tmux pane has for Claude Code.
func paneDispatch() (*dispatch.HTTPClient, error) {
	token, err := config.ReadSecretPointer("DISPATCH_TOKEN_FILE", os.Getenv("DISPATCH_TOKEN_FILE"))
	if err != nil {
		return nil, err
	}
	return dispatch.New(os.Getenv("DISPATCH_URL"), api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), nil
}

func stopSignals(args []string) []os.Signal {
	if actorLauncher(args) {
		return []os.Signal{os.Interrupt}
	}
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

func actorLauncher(args []string) bool {
	if len(args) < 2 || args[0] != "launcher" || !strings.HasPrefix(args[1], "-") {
		return false
	}
	actor := false
	for _, arg := range args[1:] {
		if arg == "--" {
			break
		}
		name, value, valued := strings.Cut(arg, "=")
		if name != "--"+launcher.ActorFlag {
			continue
		}
		if !valued {
			actor = true
			continue
		}
		parsed, err := strconv.ParseBool(value)
		actor = err == nil && parsed
	}
	return actor
}

const roleInitUsage = "usage: legion launcher role-init --roles-dir <dir> --home-layers <dir> --role <role> --generation <n> [--home <dir>] [--home-mounts <dir>] [--fixed-root <dir>] [--temp-dir <dir>] [--admin-dir <dir>] [--microvm] [--own-home] [--preloads] [--session-dsn-file <path> --session-dsn-fd <n>] --status-fd <n> -- <shim argv…>"

func newRoleInitCommand(stdout, stderr io.Writer) *cobra.Command {
	return newRoleInitCommandRunning(stdout, stderr, launcher.RoleInit)
}

func newRoleInitCommandRunning(stdout, stderr io.Writer, roleInit func(context.Context, launcher.RoleInitConfig) error) *cobra.Command {
	own := redact.Writer(stderr)
	cmd := &cobra.Command{
		Use:    strings.TrimPrefix(roleInitUsage, "usage: legion launcher "),
		Short:  "the init of one role generation's namespaces (the launcher runs it, never a person)",
		Hidden: true,
	}
	flags := cmd.Flags()
	cover := launcher.RoleCoverFlags(flags)
	microVM := flags.Bool(launcher.MicroVMFlag, false, launcher.MicroVMFlagUsage)
	ownHome := flags.Bool(launcher.OwnHomeFlag, false, launcher.OwnHomeFlagUsage)
	preloads := flags.Bool(launcher.PreloadsFlag, false, launcher.PreloadsFlagUsage)
	role := flags.String("role", "", "the role whose namespaces this process is the init of")
	generation := flags.Uint64("generation", 0, "the generation this role-init runs, which names its own overlay work directory")
	statusFD := flags.Int("status-fd", 0, "the descriptor to report the shim's own wait status on")
	dsnFile := flags.String(launcher.DSNFileFlag, "", launcher.DSNFileFlagUsage)
	dsnFD := flags.Int(launcher.DSNFDFlag, 0, launcher.DSNFDFlagUsage)
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		fmt.Fprintf(own, "legion launcher role-init: %v\n%s\n", err, roleInitUsage)
		return clicmd.ExitCode(launcher.RoleInitSetupFailedExit)
	})
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		argv, err := afterDash(cmd, args)
		if err != nil || len(argv) == 0 {
			if err != nil {
				fmt.Fprintf(own, "legion launcher role-init: %v\n", err)
			}
			fmt.Fprintln(own, roleInitUsage)
			return launcher.RoleInitSetupFailedExit
		}
		if err := roleInit(ctx, launcher.RoleInitConfig{
			RoleCover: cover(), Role: *role, Generation: *generation, StatusFD: *statusFD,
			Argv: argv, MicroVM: *microVM, OwnHome: *ownHome, Preloads: *preloads, DSNFile: *dsnFile, DSNFD: *dsnFD, Stdout: stdout, Stderr: stderr,
		}); errors.Is(err, launcher.ErrRoleLeft) {
			fmt.Fprintln(own, err)
			return launcher.RoleLeftExit
		} else if err != nil {
			fmt.Fprintln(own, err)
			var missing runtime.MissingCheckout
			if errors.As(err, &missing) {
				return launcher.RoleInitMissingCheckoutExit
			}
			return launcher.RoleInitSetupFailedExit
		}
		return 0
	})
	return cmd
}

const volumeTrimDeleteUsage = "usage: legion launcher volume-trim-delete --roles-dir <dir> --home-layers <dir> [--home <dir>] [--home-mounts <dir>] [--fixed-root <dir>] [--temp-dir <dir>] [--admin-dir <dir>] [--microvm] (the cache trimmer's own deleter, which the launcher starts: run by hand, it refuses unless it is the init of a PID namespace of its own, or with --microvm unless it runs in the one-uid user namespace the launcher's clone makes)"

func newVolumeTrimDeleteCommand(stdout, stderr io.Writer) *cobra.Command {
	stderr = redact.Writer(stderr)
	cmd := &cobra.Command{
		Use:    strings.TrimPrefix(volumeTrimDeleteUsage, "usage: legion launcher "),
		Short:  "the cache trimmer's deleter, which one sweep makes its removals through (the launcher runs it, never a person)",
		Hidden: true,
		Args:   clicmd.NoArguments,
	}
	cover := launcher.RoleCoverFlags(cmd.Flags())
	microVM := cmd.Flags().Bool(launcher.MicroVMFlag, false, launcher.MicroVMFlagUsage)
	cmd.RunE = clicmd.Runs(func(context.Context, []string) int {
		if err := launcher.VolumeTrimDelete(cover(), *microVM, os.Stdin, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	})
	return cmd
}

const workspaceReadUsage = "usage: legion launcher workspace-read --roles-dir <dir> --home-layers <dir> [--home <dir>] [--home-mounts <dir>] [--fixed-root <dir>] [--temp-dir <dir>] [--admin-dir <dir>] [--microvm] [--merged-head <id>]... [--issue <key>] --workspace <dir> --budget-ms <n> (the launcher's own read of the issue's workspace, which the launcher starts: run by hand, it refuses unless it is the init of a PID namespace of its own, or with --microvm unless it runs in the one-uid user namespace the launcher's clone makes)"

func newWorkspaceReadCommand(stdout, stderr io.Writer) *cobra.Command {
	stderr = redact.Writer(stderr)
	cmd := &cobra.Command{
		Use:    strings.TrimPrefix(workspaceReadUsage, "usage: legion launcher "),
		Short:  "the launcher's read of the issue's workspace, in a namespace of its own (the launcher runs it, never a person)",
		Hidden: true,
		Args:   clicmd.NoArguments,
	}
	cover := launcher.RoleCoverFlags(cmd.Flags())
	microVM := cmd.Flags().Bool(launcher.MicroVMFlag, false, launcher.MicroVMFlagUsage)
	issue := cmd.Flags().String("issue", "", "the issue whose tasks' working copies, beside its workspace, the read records first")
	dir := cmd.Flags().String("workspace", "", "the issue's workspace to read, an absolute path")
	budget := cmd.Flags().Int64("budget-ms", 0, "the read's budget in milliseconds, which its jj commands hold")
	mergedHeads := cmd.Flags().StringArray(launcher.MergedHeadFlag, nil, "the final head of one of the issue's merged pull requests, a commit id, which the read leaves out with its ancestors; repeated for each")
	cmd.RunE = clicmd.Runs(func(context.Context, []string) int {
		if err := launcher.WorkspaceRead(cover(), *microVM, *dir, *issue, time.Duration(*budget)*time.Millisecond, *mergedHeads, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	})
	return cmd
}

const packRefsUsage = "usage: legion launcher pack-refs --roles-dir <dir> --home-layers <dir> [--home <dir>] [--home-mounts <dir>] [--fixed-root <dir>] [--temp-dir <dir>] [--admin-dir <dir>] [--microvm] --reviews-dir <dir> --clone <dir> --status-fd <n> -- <git argv…> (the init of the namespaces the git lock sweep's pack runs git in, which the launcher starts: run by hand, it refuses unless it is the init of a PID namespace of its own, or with --microvm unless it runs in the one-uid user namespace the launcher's clone makes)"

func newPackRefsCommand(stdout, stderr io.Writer) *cobra.Command {
	own := redact.Writer(stderr)
	cmd := &cobra.Command{
		Use:    strings.TrimPrefix(packRefsUsage, "usage: legion launcher "),
		Short:  "the init of the namespaces the git lock sweep's pack runs git in (the launcher runs it, never a person)",
		Hidden: true,
	}
	flags := cmd.Flags()
	cover := launcher.RoleCoverFlags(flags)
	microVM := flags.Bool(launcher.MicroVMFlag, false, launcher.MicroVMFlagUsage)
	reviews := flags.String("reviews-dir", "", "the volume's reviews directory to cover, an absolute path")
	clone := flags.String("clone", "", "the clone git runs in, an absolute path")
	statusFD := flags.Int("status-fd", 0, "the descriptor to report git's own wait status on")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		fmt.Fprintf(own, "legion launcher pack-refs: %v\n%s\n", err, packRefsUsage)
		return clicmd.ExitCode(launcher.PackRefsSetupFailedExit)
	})
	cmd.RunE = clicmd.Runs(func(_ context.Context, args []string) int {
		argv, err := afterDash(cmd, args)
		if err != nil || len(argv) == 0 {
			if err != nil {
				fmt.Fprintf(own, "legion launcher pack-refs: %v\n", err)
			}
			fmt.Fprintln(own, packRefsUsage)
			return launcher.PackRefsSetupFailedExit
		}
		if err := launcher.PackRefs(launcher.PackRefsConfig{
			RoleCover: cover(), ReviewsDir: *reviews, Clone: *clone, StatusFD: *statusFD,
			Argv: argv, MicroVM: *microVM, Stdout: stdout, Stderr: stderr,
		}); err != nil {
			fmt.Fprintln(own, err)
			return launcher.PackRefsSetupFailedExit
		}
		return 0
	})
	return cmd
}

const watchmanUsage = "usage: legion launcher watchman --roles-dir <dir> --home-layers <dir> [--home <dir>] [--home-mounts <dir>] [--fixed-root <dir>] [--temp-dir <dir>] [--admin-dir <dir>] [--microvm] --workspace <dir> --state-dir <dir> (the init of the namespaces the pod's watchman runs in, which the launcher starts: run by hand, it refuses unless it is the init of a PID namespace of its own, or with --microvm unless it runs in the one-uid user namespace the launcher's clone makes)"

func newWatchmanCommand(stdout, stderr io.Writer) *cobra.Command {
	own := redact.Writer(stderr)
	cmd := &cobra.Command{
		Use:    strings.TrimPrefix(watchmanUsage, "usage: legion launcher "),
		Short:  "the init of the namespaces the pod's watchman runs in (the launcher runs it, never a person)",
		Hidden: true,
	}
	flags := cmd.Flags()
	cover := launcher.RoleCoverFlags(flags)
	microVM := flags.Bool(launcher.MicroVMFlag, false, launcher.MicroVMFlagUsage)
	workspace := flags.String("workspace", "", "the issue's workspace watchman watches, an absolute path")
	stateDir := flags.String("state-dir", "", "the directory of the socket every role is told and watchman's listener, statefile and log, an absolute path")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		fmt.Fprintf(own, "legion launcher watchman: %v\n%s\n", err, watchmanUsage)
		return clicmd.ExitCode(launcher.WatchmanSetupFailedExit)
	})
	cmd.RunE = clicmd.Runs(func(_ context.Context, args []string) int {
		if len(args) > 0 {
			fmt.Fprintf(own, "legion launcher watchman: unexpected argument %q\n%s\n", args[0], watchmanUsage)
			return launcher.WatchmanSetupFailedExit
		}
		if err := launcher.Watchman(launcher.WatchmanConfig{
			RoleCover: cover(), MicroVM: *microVM, Workspace: *workspace, StateDir: *stateDir,
			Stdout: redact.Writer(stdout), Stderr: redact.Writer(stderr),
		}); err != nil {
			fmt.Fprintln(own, err)
			return launcher.WatchmanSetupFailedExit
		}
		return 0
	})
	return cmd
}

const dockerdUsage = "usage: legion launcher dockerd --roles-dir <dir> --home-layers <dir> [--home <dir>] [--home-mounts <dir>] [--fixed-root <dir>] [--temp-dir <dir>] [--admin-dir <dir>] [--reviews-dir <dir>] -- <dockerd argv…> (dockerd's start in rootlesskit's child, which dockerd-rootless.sh runs for an actor's launcher run with --docker: run by hand, it refuses unless _DOCKERD_ROOTLESS_CHILD=1)"

func newDockerdCommand(stderr io.Writer) *cobra.Command {
	own := redact.Writer(stderr)
	cmd := &cobra.Command{
		Use:    strings.TrimPrefix(dockerdUsage, "usage: legion launcher "),
		Short:  "dockerd's start in rootlesskit's child, over the cover of every role (the launcher runs it through dockerd-rootless.sh, never a person)",
		Hidden: true,
	}
	cover := launcher.RoleCoverFlags(cmd.Flags())
	reviews := cmd.Flags().String(launcher.DockerdReviewsFlag, "", "the volume's reviews directory to cover, an absolute path")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		fmt.Fprintf(own, "legion launcher dockerd: %v\n%s\n", err, dockerdUsage)
		return clicmd.ExitCode(1)
	})
	cmd.RunE = clicmd.Runs(func(_ context.Context, args []string) int {
		argv, err := afterDash(cmd, args)
		if err != nil {
			fmt.Fprintf(own, "legion launcher dockerd: %v\n%s\n", err, dockerdUsage)
			return 1
		}
		code, err := launcher.Dockerd(cover(), *reviews, argv)
		if err != nil {
			fmt.Fprintln(own, err)
			return 1
		}
		return code
	})
	return cmd
}
