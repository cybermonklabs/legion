// Package tmux is the runtime that runs every agent as a pane on the daemon's private tmux server:
// `legion worker-shim` in the pane, dialing the daemon's worker stream listener, with the agent's
// harness under it — Oh My Pi, or another the role's backend names, each run by its Launcher.
//
// One window per issue: the issue's first process opens a window named for it, and a later one
// splits into it while a pane recorded there still verifies as its recorded process. A pane is
// never known by its id alone — a recreated server reissues ids from %0, and the kernel reissues
// pids — so every locator records the pane's root pid and that process's /proc start ticks at
// launch (its incarnation), and nothing is reported alive, killed, or shared until pid, start
// ticks, and a command line naming a configured harness all check out again.
//
// The tmux runtime launches nothing but its Launchers: a third harness is an entry in
// runtime.Backends, a Launcher here, and a boot resolver in the daemon.
//
// The behaviour was ported from the TypeScript runtime LEGION-223 removed; a `tmux.ts:N` or
// `runtime-tmux.ts:N` citation at a rule names that runtime's source in this repository's history.
// The structure is Go's.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var _ runtime.Runtime = (*Runtime)(nil)

const defaultCommandTimeout = 30 * time.Second

const pollInterval = 100 * time.Millisecond

const pipeDrainDelay = time.Second

// Options is what a Runtime is built from. Every field without a stated default is required.
type Options struct {
	Project                 string
	StateDir                string
	SessionWork             handle.SessionWork
	ReviewGit               string
	ProvisionSession        func(context.Context, workspace.Request, workspace.Checkout) (workspace.Copy, error)
	StreamAddress           string
	DaemonURL               string
	EnvoyURL                string
	NatsURLs                []string
	DispatchURL             string
	DispatchTokenFile       string
	DispatchTokenBroker     bool
	GitHubBundles           func() *appauth.Bundles
	ControllerCredential    runtime.ControllerCredential
	GH                      string
	ClaimRepository         func(ctx context.Context, token claim.Token) (ghrepo.Repository, error)
	ClaimRole               func(ctx context.Context, token claim.Token) (claim.Role, error)
	Launchers               map[runtime.Backend]Launcher
	StopGrace               time.Duration
	ProbeInterval           time.Duration
	ProviderEnvDir          string
	SessionDSNFile          string
	PaneEnv                 map[string]string
	PiConfigFiles           []string
	RoleConfigFiles         map[claim.Role][]string
	LeakCheckManifestSHA256 string
	ExperimentVariants      []runtime.Variant
	TakeOver                string
	CommandTimeout          time.Duration
	Conns                   runtime.Conns
	PaneUser                *paneuser.Deployment
	LaunchGate              func(ctx context.Context) error
	TmuxPath                string
	Environ                 []string
	Executable              func() (string, error)
	Now                     func() time.Time
	Clock                   clock.Clock
	Log                     *slog.Logger
}

// Runtime is the tmux runtime. Build one with New.
type Runtime struct {
	socket                  string
	stateDir                string
	sessionWork             handle.SessionWork
	provisionSession        func(context.Context, workspace.Request, workspace.Checkout) (workspace.Copy, error)
	reviewGit               string
	streamAddress           string
	daemonURL               string
	envoyURL                string
	natsURLs                []string
	dispatchURL             string
	dispatchToken           string
	newGitHubBundles        func() *appauth.Bundles
	controllerCredential    runtime.ControllerCredential
	gh                      string
	claimRepository         func(ctx context.Context, token claim.Token) (ghrepo.Repository, error)
	claimRole               func(ctx context.Context, token claim.Token) (claim.Role, error)
	launchers               map[runtime.Backend]Launcher
	markers                 []string
	agents                  string
	stopGrace               time.Duration
	probeInterval           time.Duration
	commandTimeout          time.Duration
	conns                   runtime.Conns
	paneEnv                 map[string]string
	environ                 []string
	pane                    *paneuser.Deployment
	launchGate              func(ctx context.Context) error
	ownEnviron              []string
	tmuxPath                string
	legion                  string
	now                     func() time.Time
	clock                   clock.Clock
	log                     *slog.Logger
	providerEnvDir          string
	providerKeys            []string
	sessionDSNFile          string
	operatorEnv             map[string]string
	piConfigFiles           []string
	roleConfigFiles         map[claim.Role][]string
	takeOver                string
	leakCheckManifestSHA256 string
	paneBroker              *paneBroker
	paneMu                  sync.Mutex
	paneSessions            map[claim.Token]*paneSession

	run         func(ctx context.Context, argv []string) (result, error)
	readProc    func(path string) ([]byte, error)
	writeBundle func(root string, bundle ghconfig.Bundle, modes paneuser.Modes) ([]string, error)

	launchMu sync.Mutex

	trackedMu    sync.Mutex
	tracked      map[string]*trackedProcess
	displaced    map[claim.Token]runtime.Locator
	paneReplaced map[string]paneReplacement
}

type trackedProcess struct {
	locator           runtime.Locator
	issue             string
	ghRepo            ghrepo.Repository
	ghDefault         string
	role              claim.Role
	definition        *appauth.Planned
	paneUserConfirmed bool
}

// New builds a runtime from opts, resolving the tmux and legion binaries now so a daemon that
// cannot launch anything refuses at boot rather than at its first spawn.
func New(opts Options) (*Runtime, error) {
	switch {
	case opts.Project == "":
		return nil, errors.New("tmux runtime: no project")
	case !filepath.IsAbs(opts.StateDir):
		return nil, fmt.Errorf("tmux runtime: state directory %q is not an absolute path", opts.StateDir)
	case !strings.HasPrefix(opts.StreamAddress, "unix://") && !strings.HasPrefix(opts.StreamAddress, "tcp://"):
		return nil, fmt.Errorf("tmux runtime: stream address %q is neither unix:// nor tcp://", opts.StreamAddress)
	case opts.DaemonURL == "":
		return nil, errors.New("tmux runtime: no daemon URL")
	case opts.EnvoyURL == "":
		return nil, errors.New("tmux runtime: no Envoy URL")
	case len(opts.Launchers) == 0:
		return nil, errors.New("tmux runtime: no launcher")
	case opts.StopGrace <= 0 || opts.ProbeInterval <= 0:
		return nil, errors.New("tmux runtime: the stop grace and probe interval must be positive")
	case opts.Conns == nil:
		return nil, errors.New("tmux runtime: no connection directory")
	case (opts.DispatchURL == "") != (opts.DispatchTokenFile == ""):
		return nil, errors.New("tmux runtime: the Dispatch URL and token file must be configured together")
	case opts.DispatchTokenBroker && opts.DispatchURL == "":
		return nil, errors.New("tmux runtime: dispatch_token_broker gives each Oh My Pi pane a Dispatch identity of its own, and no dispatch_url names the Dispatch it trades for")
	case opts.DispatchTokenFile != "" && !filepath.IsAbs(opts.DispatchTokenFile):
		return nil, errors.New("tmux runtime: the Dispatch token file's path is not absolute")
	case opts.GitHubBundles != nil && !filepath.IsAbs(opts.GH):
		return nil, fmt.Errorf("tmux runtime: the real gh a pane's `legion gh` runs is %q, not an absolute path", opts.GH)
	case opts.GitHubBundles != nil && opts.ClaimRepository == nil:
		return nil, errors.New("tmux runtime: a GitHub bundle source needs the daemon's record of each claim's repository (ClaimRepository)")
	case opts.GitHubBundles != nil && opts.ControllerCredential == nil:
		return nil, errors.New("tmux runtime: a GitHub bundle source needs the controller's own credential, which answers by default owner (ControllerCredential)")
	case opts.GitHubBundles != nil && opts.ClaimRole == nil:
		return nil, errors.New("tmux runtime: a GitHub bundle source needs the daemon's record of each claim's role (ClaimRole)")
	case opts.SessionDSNFile != "" && !filepath.IsAbs(opts.SessionDSNFile):
		return nil, fmt.Errorf("tmux runtime: session database URL file %q is not an absolute path", opts.SessionDSNFile)
	case opts.TakeOver != "" && opts.TakeOver != TakeOverKubernetes:
		return nil, fmt.Errorf("tmux runtime: take_over %q is not a runtime it takes claims over from (%s)", opts.TakeOver, TakeOverKubernetes)
	case opts.PaneUser != nil && !opts.PaneUser.Whole():
		return nil, errors.New("tmux runtime: a pane user that is not whole: paneuser.NewDeployment builds the pane user whole, and a deployment that names none has no pane user at all")
	}
	takeOver := ""
	if opts.TakeOver == TakeOverKubernetes {
		takeOver = runtime.RuntimeSandbox
	}
	environ := opts.Environ
	if environ == nil {
		environ = os.Environ()
	}
	executable := opts.Executable
	if executable == nil {
		executable = os.Executable
	}
	legion, err := executable()
	if err != nil {
		return nil, fmt.Errorf("tmux runtime: resolve the legion binary panes run: %w", err)
	}
	paneEnv := PaneUserEnvironment(environ, opts.PaneUser.Account())
	modelHostsPastTheAirlock(paneEnv, opts.PaneEnv, environ)
	var providerKeys []string
	if opts.ProviderEnvDir != "" {
		if providerKeys, err = readProviderKeyNames(opts.ProviderEnvDir); err != nil {
			return nil, err
		}
	}
	if err := CheckOperatorNames(environ, opts.PaneUser.Account(), opts.PaneEnv, providerKeys, opts.DispatchTokenFile != ""); err != nil {
		return nil, err
	}
	var broker *paneBroker
	if opts.DispatchTokenBroker {
		if err := CheckBrokerPaneEnv(opts.PaneEnv); err != nil {
			return nil, err
		}
		if broker, err = newPaneBroker(environ, opts.Log); err != nil {
			return nil, err
		}
	}
	overlays := slices.Clone(opts.PiConfigFiles)
	for _, files := range opts.RoleConfigFiles {
		overlays = append(overlays, files...)
	}
	overlays = append(overlays, runtime.VariantOverlays(opts.ExperimentVariants)...)
	for _, path := range overlays {
		if !filepath.IsAbs(path) || strings.Contains(path, ":") {
			return nil, fmt.Errorf("tmux runtime: Oh My Pi overlay %q is not an absolute path PI_CONFIG_FILES can name", path)
		}
	}
	if !filepath.IsAbs(opts.TmuxPath) {
		return nil, fmt.Errorf("tmux runtime: the tmux this daemon runs is %q, which is no absolute path (boot resolves it, as it resolves the daemon's git, jj and gh)", opts.TmuxPath)
	}
	for backend := range opts.Launchers {
		if !runtime.Backends[backend].LaunchedBy(runtime.RuntimeTmux) {
			return nil, fmt.Errorf("tmux runtime: a launcher for %q, which the tmux runtime does not launch", backend)
		}
	}
	markers, agents := agentMarkers(opts.Launchers)
	r := &Runtime{
		socket:                  "legion-" + opts.Project,
		stateDir:                opts.StateDir,
		sessionWork:             opts.SessionWork,
		provisionSession:        opts.ProvisionSession,
		reviewGit:               opts.ReviewGit,
		streamAddress:           opts.StreamAddress,
		daemonURL:               opts.DaemonURL,
		envoyURL:                opts.EnvoyURL,
		natsURLs:                opts.NatsURLs,
		dispatchURL:             opts.DispatchURL,
		dispatchToken:           opts.DispatchTokenFile,
		newGitHubBundles:        opts.GitHubBundles,
		controllerCredential:    opts.ControllerCredential,
		gh:                      opts.GH,
		claimRepository:         opts.ClaimRepository,
		claimRole:               opts.ClaimRole,
		launchers:               opts.Launchers,
		markers:                 markers,
		agents:                  agents,
		stopGrace:               opts.StopGrace,
		probeInterval:           opts.ProbeInterval,
		commandTimeout:          opts.CommandTimeout,
		conns:                   opts.Conns,
		paneEnv:                 paneEnv,
		pane:                    opts.PaneUser,
		launchGate:              opts.LaunchGate,
		ownEnviron:              environ,
		tmuxPath:                opts.TmuxPath,
		legion:                  legion,
		now:                     opts.Now,
		clock:                   opts.Clock,
		log:                     opts.Log,
		providerEnvDir:          opts.ProviderEnvDir,
		providerKeys:            providerKeys,
		sessionDSNFile:          opts.SessionDSNFile,
		operatorEnv:             opts.PaneEnv,
		piConfigFiles:           opts.PiConfigFiles,
		roleConfigFiles:         opts.RoleConfigFiles,
		takeOver:                takeOver,
		leakCheckManifestSHA256: opts.LeakCheckManifestSHA256,
		readProc:                os.ReadFile,
		writeBundle:             ghconfig.WriteBundle,
		tracked:                 map[string]*trackedProcess{},
		displaced:               map[claim.Token]runtime.Locator{},
		paneReplaced:            map[string]paneReplacement{},
		paneBroker:              broker,
		paneSessions:            map[claim.Token]*paneSession{},
	}
	if r.commandTimeout == 0 {
		r.commandTimeout = defaultCommandTimeout
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.clock == nil {
		r.clock = clock.Real()
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	r.environ = daemonClientEnvironment(paneEnv, environ)
	r.run = r.runTmux
	if r.takeOver != "" {
		r.log.Warn("tmux runtime: runtime.tmux.take_over is set, so this runtime resumes the other runtime's claims without waiting out their processes; remove the key once the move is done (docs/deployment.md, \"Moving a project onto tmux\", step 5)",
			"takeOver", opts.TakeOver, "takesOver", r.takeOver)
	}
	return r, nil
}

// Socket is the private server's socket and session name, `legion-<project>`.
func (r *Runtime) Socket() string { return r.socket }

// ProvisionsWorkspaces is false: a pane runs in a workspace the daemon provisioned under its own
// state directory before the launch.
func (r *Runtime) ProvisionsWorkspaces() bool { return false }

// ProvisionBound is zero: a pane starts the agent at once, with no init phase to provision
// first.
func (r *Runtime) ProvisionBound() time.Duration { return 0 }

// LaunchBound is zero, no bound stated: a pane start is a local tmux command with no cluster wait,
// each invocation already bounded by its own command timeout (runTmux).
func (r *Runtime) LaunchBound() time.Duration { return 0 }

// PodDrift is nil: a pane is not a place built from a configuration — it has no pod, no image and
// no template — so no process of this runtime ever drifts from one, and no update round is ever
// opened over a pane.
func (r *Runtime) PodDrift(context.Context, runtime.Known) (runtime.DriftReasons, error) {
	return nil, nil
}

// PodRepository is "": a pane shares no place with the other processes of its issue — there is
// no pod here, and nothing a repository was cloned into once and for all — so this runtime
// states nothing about what any process of it was built from.
//
// So a correction of an issue's repository replaces nothing under this runtime and opens no
// update round: the daemon reads no drift it could open one over, and ReplacePod below would do
// nothing if it did. What a correction reaches a pane through is its next launch, which
// provisions a workspace of the new repository under the daemon's state directory, that
// directory being the repository's own (workspace.Location), and tells the worker both
// repositories (daemon's addressingFragment). docs/deployment.md says that ("How workspaces are
// provisioned on the host"), as do the running and troubleshooting guides under
// docs/site/src/content/docs/legion; docs/kubernetes/the-disk-dies-with-its-pod.md says the pod replacement is its own
// runtime's.
func (r *Runtime) PodRepository(context.Context, runtime.Known) (string, error) { return "", nil }

// ReplacePod does nothing and returns nil: this runtime has no pod to replace, and a pane is
// ended by the claim's own Suspend and Release. due is never asked, because nothing here waits
// and nothing here is ended: there is no write for a caller's re-read to come one statement
// before.
func (r *Runtime) ReplacePod(context.Context, runtime.Known, func(context.Context) error) error {
	return nil
}

// CleanupTree holds nothing per tree: each pane is one claim's process, ended by its Release, and
// each workspace is the outbox's to remove (workspace_remove).
func (r *Runtime) CleanupTree(context.Context, string) error { return nil }

type result struct {
	stdout, stderr string
	exitCode       int
	timedOut       time.Duration
	signal         string
}

func (r *Runtime) runTmux(ctx context.Context, argv []string) (result, error) {
	bounded, cancel := r.clock.WithTimeout(ctx, r.commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(bounded, r.tmuxPath, argv[1:]...)
	cmd.Env = r.environ
	cmd.WaitDelay = pipeDrainDelay
	killed := procgroup.KilledByContext(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := result{stdout: stdout.String(), stderr: stderr.String()}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return result{}, ctx.Err()
	}
	if killed() {
		res.exitCode, res.timedOut = -1, r.commandTimeout
		return res, nil
	}
	if end := procgroup.Ended(err); end.Signal != "" {
		res.exitCode, res.signal = -1, end.Signal
		return res, nil
	}
	if runErr := procgroup.Err(err); runErr != nil {
		return result{}, fmt.Errorf("run tmux %s: %w", verb(argv), runErr)
	}
	res.exitCode = cmd.ProcessState.ExitCode()
	return res, nil
}

func verb(argv []string) string {
	for i := 0; i+2 < len(argv); i++ {
		if argv[i] == "-L" {
			return argv[i+2]
		}
	}
	return strings.Join(argv, " ")
}

func failure(res result) string {
	if res.timedOut > 0 {
		return fmt.Sprintf(": timed out after %s", res.timedOut)
	}
	if detail := strings.TrimSpace(res.stderr); detail != "" {
		return ": " + detail
	}
	return ": tmux printed nothing on stderr"
}

func failed(res result) string {
	switch {
	case res.timedOut > 0:
		return fmt.Sprintf(" timed out after %s", res.timedOut)
	case res.signal != "":
		return fmt.Sprintf(" was ended by %s%s", res.signal, failure(res))
	}
	return fmt.Sprintf(" failed (exit %d)%s", res.exitCode, failure(res))
}

func exited(res result) string {
	if res.timedOut > 0 || res.signal != "" {
		return failed(res)
	}
	return fmt.Sprintf(" exited %d%s", res.exitCode, failure(res))
}

type incarnation struct {
	pid   int
	ticks uint64
}

func (i incarnation) String() string {
	return strconv.Itoa(i.pid) + ":" + strconv.FormatUint(i.ticks, 10)
}

func parseIncarnation(s string) (incarnation, error) {
	pidText, ticksText, ok := strings.Cut(s, ":")
	pid, pidErr := strconv.Atoi(pidText)
	ticks, ticksErr := strconv.ParseUint(ticksText, 10, 64)
	if !ok || pidErr != nil || ticksErr != nil || pid <= 0 {
		return incarnation{}, fmt.Errorf("incarnation %q is not <pane pid>:<start ticks>", s)
	}
	return incarnation{pid: pid, ticks: ticks}, nil
}

func (r *Runtime) paneOf(loc runtime.Locator) (string, incarnation, error) {
	if err := loc.Validate(); err != nil {
		return "", incarnation{}, err
	}
	if loc.Runtime != runtime.RuntimeTmux {
		if r.takeOver == "" && loc.Runtime == runtime.RuntimeSandbox {
			return "", incarnation{}, fmt.Errorf("tmux runtime cannot act on a %q locator (%s): a daemon that ran the project under runtime kubernetes recorded it; once every pod of that daemon is stopped, runtime.tmux.take_over: %s lets this daemon take the claim over",
				loc.Runtime, loc.Claim, TakeOverKubernetes)
		}
		return "", incarnation{}, fmt.Errorf("tmux runtime cannot act on a %q locator (%s): its process is no pane of this daemon's tmux server", loc.Runtime, loc.Claim)
	}
	inc, err := parseIncarnation(loc.Incarnation)
	if err != nil {
		return "", incarnation{}, fmt.Errorf("locator %s: %w", loc.Claim, err)
	}
	return loc.Tmux.Pane, inc, nil
}

// TakeOverKubernetes is Options.TakeOver taking over the claims a daemon running the project
// under runtime kubernetes left in the store (`runtime.tmux.take_over: kubernetes`).
const TakeOverKubernetes = "kubernetes"

func (r *Runtime) foreign(loc runtime.Locator) bool {
	return r.takeOver != "" && loc.Runtime == r.takeOver && loc.Validate() == nil
}

func (r *Runtime) displacedObservation(loc runtime.Locator) runtime.Observation {
	return runtime.Observation{
		Locator: loc, Kind: runtime.Gone, At: r.now(), Displaced: true,
		Detail: fmt.Sprintf("its %s is another runtime's (%s) process, no pane of this daemon's tmux server: this daemon takes the claim over (runtime.tmux.take_over) and relaunches it here", loc.Label(), loc.Runtime),
	}
}

// Suspend stops the process within the configured stop grace; the claim's session file is the
// caller's to keep, and a later Resume continues from it.
func (r *Runtime) Suspend(ctx context.Context, loc runtime.Locator) error {
	return r.stop(ctx, loc)
}

// Release ends the claim. A pane holds nothing of a claim but its process, so a claim with no
// locator — suspended, failed, never launched — has no process to stop, and one with a locator is
// released by stopping that process within the stop grace. What the runtime holds for the claim
// is its watch, and Release lets go of all of it whether or not the stop succeeds: a pane Release
// could not stop, or one a failed Suspend left running before the claim's Release with no locator,
// is then the orphan sweep's once the daemon retires the claim, never protected by the watch until
// it ends itself. A claim the daemon still knows with its locator — a stop the operator will ask
// again — is watched again at the next sweep, which adopts exactly the located known claims.
func (r *Runtime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	defer r.untrackClaim(k.Claim)
	if k.Locator == nil {
		return nil
	}
	return r.stop(ctx, *k.Locator)
}

func (r *Runtime) stop(ctx context.Context, loc runtime.Locator) error {
	if r.foreign(loc) {
		r.log.Info("tmux runtime: nothing to stop for a process another runtime recorded", "claim", loc.Claim, "process", loc.Label())
		r.forgetDisplaced(loc)
		return nil
	}
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return err
	}
	v, err := r.verifyPane(ctx, pane, inc)
	if err != nil {
		return fmt.Errorf("stop %s: %w", loc.Claim, err)
	}
	if !v.verified() {
		return r.settleUnverified(loc, pane, inc, v)
	}
	if conn, ok := r.conns.Conn(loc.Claim); ok {
		if err := conn.Shutdown(ctx); err != nil {
			r.log.Warn("tmux runtime: shutdown frame not sent; killing the pane", "claim", loc.Claim, "pane", pane, "err", err)
		} else {
			if v, err = r.awaitNotRunning(ctx, pane, inc, r.stopGrace); err != nil {
				return fmt.Errorf("stop %s: %w", loc.Claim, err)
			}
			if !v.verified() {
				return r.settleUnverified(loc, pane, inc, v)
			}
		}
	}
	res, err := r.run(ctx, killPaneArgv(r.socket, pane))
	if err != nil {
		return fmt.Errorf("stop %s: %w", loc.Claim, err)
	}
	if res.exitCode != 0 && !paneGoneStderr.MatchString(res.stderr) {
		return fmt.Errorf("stop %s: kill-pane %s%s", loc.Claim, pane, exited(res))
	}
	r.untrack(loc)
	return nil
}

func (r *Runtime) settleUnverified(loc runtime.Locator, pane string, inc incarnation, v verdict) error {
	switch v.reason {
	case reasonListingFailed:
		return fmt.Errorf("stop %s: %s", loc.Claim, describeVerdict(pane, inc, v))
	case reasonPaneGone:
	default:
		r.log.Warn("tmux runtime: not killing a pane that is not the recorded process; treating it as gone",
			"claim", loc.Claim, "detail", describeVerdict(pane, inc, v))
	}
	r.untrack(loc)
	return nil
}

func (r *Runtime) awaitNotRunning(ctx context.Context, pane string, inc incarnation, grace time.Duration) (verdict, error) {
	deadline := r.clock.NewTimer(grace)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return verdict{}, ctx.Err()
		case <-deadline.C():
			return r.verifyPane(ctx, pane, inc)
		case <-tick.C:
			v, err := r.verifyPane(ctx, pane, inc)
			if err != nil {
				return verdict{}, err
			}
			if !v.verified() && v.reason != reasonListingFailed {
				return v, nil
			}
		}
	}
}
