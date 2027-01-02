package tmux

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/procchildren"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.Runtime = (*Runtime)(nil)

const defaultCommandTimeout = 30 * time.Second

const pollInterval = 100 * time.Millisecond

const pipeDrainDelay = time.Second

type Options struct {
	Project                 string
	StateDir                string
	StreamAddress           string
	DaemonURL               string
	EnvoyURL                string
	NatsURLs                []string
	NativeNatsURLs          []string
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
	ExecutionScopes         executionScopeStore
	AgentRuns               launcherconn.AgentRuns
	PaneUser                *paneuser.Deployment
	LaunchGate              func(ctx context.Context) error
	ProvisionTask           func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string, task runtime.TaskWorktree) (string, error)
	TmuxPath                string
	Environ                 []string
	Executable              func() (string, error)
	Now                     func() time.Time
	Clock                   clock.Clock
	Log                     *slog.Logger
}

type executionScopeStore interface {
	ReadExecutionScope(context.Context, claim.Token, uint64) (runtime.ExecutionScope, bool, error)
	UnresolvedClaimScopes(context.Context, claim.Token) ([]runtime.ExecutionScope, error)
	RequestExecutionScopeStop(context.Context, runtime.ExecutionScope) error
	ResolveExecutionScope(context.Context, runtime.ExecutionScopeEnd) error
}

type Runtime struct {
	launcherconn.Agents
	paneLaunchers           *launcherconn.Launchers
	socket                  string
	stateDir                string
	streamAddress           string
	daemonURL               string
	envoyURL                string
	natsURLs                []string
	nativeNatsURLs          []string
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
	pipeDrainDelay          time.Duration
	conns                   runtime.Conns
	executionScopes         executionScopeStore
	paneEnv                 map[string]string
	environ                 []string
	pane                    *paneuser.Deployment
	launchGate              func(ctx context.Context) error
	provisionTask           func(context.Context, string, ghrepo.Repository, string, runtime.TaskWorktree) (string, error)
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
	listProc    func(dir string) ([]string, error)
	writeBundle func(root string, bundle ghconfig.Bundle, modes paneuser.Modes) ([]string, error)

	launchMu sync.Mutex

	trackedMu    sync.Mutex
	tracked      map[string]*trackedProcess
	displaced    map[claim.Token]runtime.Locator
	paneReplaced map[string]paneReplacement

	conversationUnknown map[string]bool
}

type trackedProcess struct {
	locator           runtime.Locator
	issue             string
	ghRepo            ghrepo.Repository
	ghDefault         string
	role              claim.Role
	paneUserConfirmed bool
}

func New(opts Options) (*Runtime, error) {
	brokerOnly := opts.DispatchTokenBroker && opts.DispatchURL != "" && runtime.TmuxDispatchUsesOnlyBroker(slices.Collect(maps.Keys(opts.Launchers)))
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
	case (opts.DispatchURL == "") != (opts.DispatchTokenFile == "") && !brokerOnly:
		return nil, errors.New("tmux runtime: the Dispatch URL and token file must be configured together")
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
	if err := CheckOperatorNames(environ, opts.PaneUser.Account(), opts.PaneEnv, providerKeys, opts.DispatchURL != "", opts.DispatchTokenBroker); err != nil {
		return nil, err
	}
	var broker *paneBroker
	if opts.DispatchTokenBroker {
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
		streamAddress:           opts.StreamAddress,
		daemonURL:               opts.DaemonURL,
		envoyURL:                opts.EnvoyURL,
		natsURLs:                opts.NatsURLs,
		nativeNatsURLs:          opts.NativeNatsURLs,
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
		executionScopes:         opts.ExecutionScopes,
		paneEnv:                 paneEnv,
		pane:                    opts.PaneUser,
		launchGate:              opts.LaunchGate,
		provisionTask:           opts.ProvisionTask,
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
		listProc:                procchildren.Names,
		writeBundle:             ghconfig.WriteBundle,
		tracked:                 map[string]*trackedProcess{},
		displaced:               map[claim.Token]runtime.Locator{},
		conversationUnknown:     map[string]bool{},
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
	r.paneLaunchers = launcherconn.New(opts.AgentRuns, func(*launcherconn.Session, shimwire.Frame) {}, r.log)
	r.Agents = r.paneLaunchers.Agents()
	r.environ = daemonClientEnvironment(paneEnv, environ)
	r.run = r.runTmux
	if r.takeOver != "" {
		r.log.Warn("tmux runtime: runtime.tmux.take_over is set, so this runtime resumes the other runtime's claims without waiting out their processes; remove the key once the move is done",
			"takeOver", opts.TakeOver, "takesOver", r.takeOver)
	}
	return r, nil
}

func (r *Runtime) Socket() string { return r.socket }

func (r *Runtime) ProvisionsWorkspaces() bool { return false }

func (r *Runtime) ProvisionBound() time.Duration { return 0 }

func (r *Runtime) LaunchBound() time.Duration { return 0 }

func (r *Runtime) PodDrift(context.Context, runtime.Known) (runtime.DriftReasons, error) {
	return nil, nil
}

func (r *Runtime) PodRepository(context.Context, runtime.Known) (string, error) { return "", nil }

func (r *Runtime) ReplacePod(context.Context, runtime.Known, func(context.Context) error) error {
	return nil
}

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
	if r.pipeDrainDelay > 0 {
		cmd.WaitDelay = r.pipeDrainDelay
	}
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

// incarnation is the process of a pane. A launcher's process outlives its pane while it ends what
// runs below it.
type incarnation struct {
	pid      int
	ticks    uint64
	launcher bool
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
	inc.launcher = loc.Tmux.Generation != 0
	return loc.Tmux.Pane, inc, nil
}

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

func (r *Runtime) TrackTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if loc.LauncherID() != "" {
		if _, connected := r.AgentConnection(loc.Claim, loc.LauncherID(), generation); !connected {
			return fmt.Errorf("task scope of %s has no connected launcher", loc.Claim)
		}
		return nil
	}
	_, _, err := r.taskScopeConn(ctx, loc, generation)
	return err
}

func (r *Runtime) taskScopeConn(ctx context.Context, loc runtime.Locator, generation uint64) (runtime.Conn, runtime.TaskScopeConn, error) {
	conn, ok := r.conns.Conn(loc.Claim)
	if !ok {
		if scoped, available := r.conns.(interface {
			ScopeStopConn(claim.Token) (runtime.Conn, bool)
		}); available {
			conn, ok = scoped.ScopeStopConn(loc.Claim)
		}
	}
	if !ok {
		return nil, nil, fmt.Errorf("task scope of %s has no worker connection", loc.Claim)
	}
	peer, ok := conn.(runtime.TaskScopeConn)
	if !ok {
		return nil, nil, fmt.Errorf("task scope of %s has no process witness", loc.Claim)
	}
	pid, gen, err := peer.TaskScopePeer()
	if err != nil {
		return nil, nil, err
	}
	if gen != generation {
		return nil, nil, fmt.Errorf("task scope of %s: the worker connection is from another generation", loc.Claim)
	}
	if err := r.VerifyTaskScopePeer(ctx, loc, pid); err != nil {
		return nil, nil, err
	}
	return conn, peer, nil
}

func (r *Runtime) VerifyTaskScopePeer(ctx context.Context, loc runtime.Locator, pid int) error {
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return err
	}
	verified, err := r.verifyPane(ctx, pane, inc)
	if err != nil {
		return err
	}
	if !verified.verified() {
		return fmt.Errorf("task scope of %s: %s", loc.Claim, describeVerdict(pane, inc, verified))
	}
	shimPID, _, err := r.paneShim(inc)
	if err != nil {
		return err
	}
	if pid != shimPID {
		return fmt.Errorf("task scope of %s: the worker connection is from another process", loc.Claim)
	}
	return nil
}

func (r *Runtime) ExecutionScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64) (runtime.ExecutionScopeEndKind, error) {
	if r.foreign(loc) || loc.Tmux == nil || generation == 0 {
		return "", nil
	}
	scope, found, err := r.storedScope(ctx, loc, generation)
	if err != nil || found && !scope.EndedAt.IsZero() {
		return scope.EndKind, err
	}
	if found && scope.StopReason != "" {
		return r.scopeEndFromPane(ctx, loc)
	}
	if loc.LauncherID() != "" {
		if loc.Tmux.Generation == generation && r.launcherScopeEnded(loc, generation) {
			return runtime.ScopeLocalEnded, nil
		}
		return "", nil
	}
	_, peer, err := r.taskScopeConn(ctx, loc, generation)
	if err != nil {
		return "", nil
	}
	check, cancel := context.WithCancel(ctx)
	cancel()
	if peer.TaskScopeEnded(check) {
		return runtime.ScopeLocalEnded, nil
	}
	return "", nil
}

func (r *Runtime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if r.foreign(loc) || loc.Tmux == nil || generation == 0 {
		return fmt.Errorf("stop %s generation %d: the exact local scope is unknown", loc.Claim, generation)
	}
	if loc.LauncherID() != "" {
		return r.stopLauncherScope(ctx, loc, generation)
	}
	scope, found, err := r.storedScope(ctx, loc, generation)
	if err != nil || found && !scope.EndedAt.IsZero() {
		return err
	}
	if found && scope.StopReason != "" {
		return r.stopScopeViaPane(ctx, scope)
	}
	if found && !scope.Locator.OutsideTask && r.paneHasPreScopeShim(ctx, loc) {
		scope.StopReason = "the worker shim started before scope receipts were enabled"
		if err := r.executionScopes.RequestExecutionScopeStop(ctx, scope); err != nil {
			return err
		}
		return r.stopScopeViaPane(ctx, scope)
	}
	conn, peer, err := r.taskScopeConn(ctx, loc, generation)
	if err != nil {
		return err
	}
	if err := conn.Shutdown(ctx); err != nil {
		return err
	}
	stopping, cancel := context.WithTimeout(ctx, r.stopGrace)
	defer cancel()
	if !peer.TaskScopeEnded(stopping) {
		return fmt.Errorf("stop task %s generation %d: the shim did not prove its process scope ended", loc.Claim, generation)
	}
	return nil
}

func (r *Runtime) paneHasPreScopeShim(ctx context.Context, loc runtime.Locator) bool {
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return false
	}
	v, err := r.verifyPane(ctx, pane, inc)
	if err != nil || !v.verified() {
		return false
	}
	hasReceiptFlag := false
	_, _, err = r.paneProgram(inc, "worker shim", func(cmdline []byte) bool {
		args := bytes.Split(cmdline, []byte{0})
		if len(args) < 3 || string(args[1]) != "worker-shim" {
			return false
		}
		for _, arg := range args[2:] {
			if string(arg) == "--" {
				break
			}
			if key, _, _ := strings.Cut(string(arg), "="); key == "--task-process-scope" {
				hasReceiptFlag = true
			}
		}
		return true
	})
	return err == nil && !hasReceiptFlag
}

func (r *Runtime) scopeEndFromPane(ctx context.Context, loc runtime.Locator) (runtime.ExecutionScopeEndKind, error) {
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return "", err
	}
	v, err := r.readPane(ctx, pane, inc)
	if err != nil || v.reason != reasonPaneGone && v.reason != reasonStatUnreadable {
		return "", err
	}
	ticks, alive, err := r.startTicks(inc.pid)
	if err != nil || alive && ticks == inc.ticks {
		return "", err
	}
	if saved := loc.Tmux.LauncherIncarnation; saved != "" && saved != loc.Incarnation {
		launcher, err := parseIncarnation(saved)
		if err != nil {
			return "", err
		}
		ticks, alive, err := r.startTicks(launcher.pid)
		if err != nil || alive && ticks == launcher.ticks {
			return "", err
		}
	}
	return runtime.ScopeLocalEnded, nil
}

func (r *Runtime) stopScopeViaPane(ctx context.Context, scope runtime.ExecutionScope) error {
	loc := *scope.Locator
	if err := r.stop(ctx, loc); err != nil {
		return scopeEndUnconfirmed(loc, scope.Generation, fmt.Errorf("%s: %w", scope.StopReason, err))
	}
	kind, err := r.scopeEndFromPane(ctx, loc)
	if err != nil {
		return scopeEndUnconfirmed(loc, scope.Generation, fmt.Errorf("%s: %w", scope.StopReason, err))
	}
	if kind == "" {
		return scopeEndUnconfirmed(loc, scope.Generation, fmt.Errorf("%s: its recorded pane process has no confirmed end", scope.StopReason))
	}
	return r.executionScopes.ResolveExecutionScope(ctx, scope.End(kind, r.now()))
}

func (r *Runtime) storedScope(ctx context.Context, loc runtime.Locator, generation uint64) (runtime.ExecutionScope, bool, error) {
	if r.executionScopes == nil {
		return runtime.ExecutionScope{}, false, nil
	}
	matches := func(saved *runtime.Locator) bool {
		return saved != nil && saved.Runtime == loc.Runtime && saved.Claim == loc.Claim &&
			saved.Incarnation == loc.Incarnation && saved.Tmux != nil && *saved.Tmux == *loc.Tmux
	}
	scope, found, err := r.executionScopes.ReadExecutionScope(ctx, loc.Claim, generation)
	if err != nil {
		return runtime.ExecutionScope{}, false, err
	}
	if found {
		if !matches(scope.Locator) {
			return runtime.ExecutionScope{}, false, scopeEndUnconfirmed(loc, generation, errors.New("saved scope has a different locator"))
		}
		return scope, true, nil
	}
	scopes, err := r.executionScopes.UnresolvedClaimScopes(ctx, loc.Claim)
	if err != nil {
		return runtime.ExecutionScope{}, false, err
	}
	for _, scope := range scopes {
		if scope.Generation == generation && matches(scope.Locator) {
			return scope, true, nil
		}
	}
	return runtime.ExecutionScope{}, false, nil
}

func (r *Runtime) launcherScopeEnded(loc runtime.Locator, generation uint64) bool {
	return loc.Tmux != nil && loc.Tmux.Generation == generation && r.paneLaunchers.PaneScopeEnded(loc)
}

func scopeEndUnconfirmed(loc runtime.Locator, generation uint64, err error) error {
	return &fault.Error{Boundary: fault.WorkerRuntimeBoundary, Op: fault.StopWorker, Class: fault.Transient, Code: "ScopeEndUnconfirmed",
		Err: fmt.Errorf("stop %s generation %d in %s: %w", loc.Claim, generation, loc.Label(), err)}
}

func (r *Runtime) stopLauncherScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if loc.Tmux.Generation != generation {
		return scopeEndUnconfirmed(loc, generation, errors.New("its launcher belongs to another generation"))
	}
	scope, found, err := r.storedScope(ctx, loc, generation)
	if err != nil {
		return err
	}
	if r.executionScopes != nil && !found {
		return scopeEndUnconfirmed(loc, generation, errors.New("the daemon has no saved execution scope"))
	}
	if found && !scope.EndedAt.IsZero() {
		return r.stop(ctx, loc)
	}
	if found && scope.StopRequestedAt.IsZero() {
		if err := r.executionScopes.RequestExecutionScopeStop(ctx, scope); err != nil {
			return err
		}
	}
	if !r.launcherScopeEnded(loc, generation) {
		if found && scope.StopReason != "" {
			return r.stopScopeViaPane(ctx, scope)
		}
		if err := r.requestLauncherScopeEnd(ctx, loc, generation); err != nil {
			return err
		}
	}
	if found {
		if err := r.executionScopes.ResolveExecutionScope(ctx, scope.End(runtime.ScopeLocalEnded, r.now())); err != nil {
			return err
		}
	}
	return r.stop(ctx, loc)
}

func (r *Runtime) requestLauncherScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64) error {
	command := shimwire.LauncherStop{ID: "scope-stop-" + rand.Text(), Generation: generation, ProveScope: true,
		GraceMs: int(r.stopGrace.Milliseconds())}
	request, cancel := context.WithTimeout(ctx, r.stopGrace+r.commandTimeout)
	defer cancel()
	if err := r.paneLaunchers.StopPane(request, loc, command); err != nil {
		return scopeEndUnconfirmed(loc, generation, fmt.Errorf("launcher did not confirm the scope ended: %w", err))
	}
	return nil
}

func (r *Runtime) Stop(ctx context.Context, loc runtime.Locator) error {
	if r.executionScopes != nil && loc.LauncherID() != "" && loc.Tmux != nil && !r.foreign(loc) {
		return r.stopLauncherScope(ctx, loc, loc.Tmux.Generation)
	}
	return r.stop(ctx, loc)
}

func (r *Runtime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	defer r.untrackClaim(k.Claim)
	if k.Locator == nil {
		loc, runs, err := r.recordedLauncher(k.Claim)
		if err != nil || !runs {
			return err
		}
		k.Locator = &loc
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
	if inc.launcher && (v.verified() || v.launcherRuns) {
		return r.stopLauncherPane(ctx, loc, pane, inc, v)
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
	if err := r.killPane(ctx, loc, pane); err != nil {
		return err
	}
	r.untrack(loc)
	return nil
}

func (r *Runtime) killPane(ctx context.Context, loc runtime.Locator, pane string) error {
	res, err := r.run(ctx, killPaneArgv(r.socket, pane))
	if err != nil {
		return fmt.Errorf("stop %s: %w", loc.Claim, err)
	}
	if res.exitCode != 0 && !paneGoneStderr.MatchString(res.stderr) {
		return fmt.Errorf("stop %s: kill-pane %s%s", loc.Claim, pane, exited(res))
	}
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
