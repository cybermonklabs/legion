//go:build e2e

// The runtime a live proof uses when it needs a real Oh My Pi pane and the host has no tmux. A
// Legion pod on a worker image from before dispatch://INFRA-3257 carries no tmux and may not have
// one added for a test (a tool the worker image lacks is an image change), and LINUX's worker-lean
// image, which copies the worker image's /usr/local/bin and not its /usr/bin, carries none either.
// So provider_error_retry_live_test.go — the one proof that must watch a real agent's turns fail —
// starts each worker as a child process group of the test process instead of as a pane on the
// daemon's private tmux server, wherever it runs.
//
// Everything below the pane is the real thing. An Oh My Pi worker runs the command a pane runs:
// `legion worker-shim --connect unix://<the daemon's stream socket> --boot-token-file <file> --
// <omp argv>`. It is built from this checkout's `legion` and the Oh My Pi the proof names. A
// Claude Code worker runs the same shim prefix around the inner command of
// `internal/runtime/tmux`'s own Claude Code launcher, under `sh -c` (agentCommand). A claim the
// proof stands in for runs a placeholder process instead, and the proof plays its agent
// (standsIn). The environment is `internal/runtime/tmux`'s own (tmux.PaneVariables over
// tmux.PaneInputs). That package exports the function for exactly this: a process it does not
// start that must be told what a pane is told. So the agent registers over the daemon's own HTTP
// routes, and speaks the daemon's own worker stream through the real shim. It loads this
// branch's plugins, as a pane does.
//
// What differs from `internal/runtime/tmux`, and why:
//
//   - There is no tmux, so there is no window, no pane id and no server-wide environment table.
//     The locator still says `tmux`, because `runtime.Locator.Validate` admits two runtime words,
//     and a local process is neither a pod nor nothing. Its window is the claim's issue, or
//     `controller` for the daemon's own controller, which works on no issue (launch), and its pane
//     `%<pid>`, so `Locator.Label` still reads as a place. The incarnation is
//     the tmux runtime's own `<pid>:<start ticks>`, read from /proc, so a reissued pid is told from
//     the process the locator recorded exactly as it is there.
//   - The inner Oh My Pi command is an argv rather than a shell fragment. It names the claim's
//     prompt file as a pane's does: the prompt composed (runtime.ComposePrompt) and written to
//     runtime.WriteSystemPrompt under the claim's name, and that path as the one `--append-system-prompt` value.
//   - No GitHub credential is minted and no `gh` bundle is written: the pane of this proof pushes
//     nothing, so its spec carries no repository and PaneInputs names no owners directory, which
//     is the same pane a runtime with no GitHubBundles source opens.
//   - ProvisionsWorkspaces answers true, as the Sandbox runtime does, so the daemon clones no
//     repository on its host; this runtime makes the claim's working directory itself, or finds
//     the one a proof made there before the daemon booted (workDir):
//     adoption_delivery_live_test.go makes each a jj workspace of a clone of its own, as a pod's is.
//   - AdoptWorkingCopy answers nothing, since a proof's workers commit nothing, unless the proof
//     sets adoptWithin: then the pane's own shim adopts its working copy over the claim's
//     connection, as the tmux runtime has it do, which is what adoption_delivery_live_test.go
//     proves.
//   - PodDrift, ReplacePod and CleanupTree hold nothing per place or per tree, so each answers
//     as a process-only runtime answers: no drift, nothing to replace, nothing to delete.
//
// Every child is started in a process group of its own (Setpgid), and every stop signals that
// group. So the agent and the shim go together. A failed or finished run leaves no child behind:
// the test's cleanup kills every group the runtime ever started, whatever the proof did.
//
// Three things here are a step's rather than a runtime's, and all are of that process group: a
// step kills one out from under the daemon (killProcessGroup), and a step holds the runtime's
// own reports of one claim back while it does (hold), so the death reaches the daemon through
// nothing but the read it makes at the request. claim_compaction_live_test.go's step 8 is what
// those two are for. The third holds a claim's launch at its start until a step lets it go
// (gate): adoption_delivery_live_test.go starts its tester's pane only once another claim of the
// issue is in a turn.
package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// localStopGrace is how long a stop waits for a child to end after the shutdown frame and then
// after SIGTERM, before the group is SIGKILLed. Oh My Pi's own exit on a shutdown is under a
// second once it is idle; a turn in flight takes the longer path.
const localStopGrace = 15 * time.Second

// localObserveInterval is how often the observation sweep reports every tracked process. The
// supervisor's own probe interval is the configuration's (ProbeInterval); this is the stream of
// unsolicited observations beside it.
const localObserveInterval = 2 * time.Second

// localPane is one running worker: the command, the locator the runtime minted for it, and the
// channel its Wait goroutine closes when the process group's leader has gone.
type localPane struct {
	spec    runtime.SpawnSpec
	cmd     *exec.Cmd
	locator runtime.Locator
	pid     int
	log     string
	done    chan struct{}
}

// running is whether the pane's process group's leader still runs: its Wait goroutine has not
// closed done.
func (p *localPane) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// localRuntime is the runtime itself. Conns is the daemon's own connection directory, which the
// runtime factory hands every runtime; a stop sends the shutdown frame over the claim's connection
// before it signals anything, as the tmux runtime's stop does.
type localRuntime struct {
	t        *testing.T
	stateDir string
	legion   string
	omp      string
	// claude is the Claude Code launch a spawn on runtime.BackendClaude runs, as the daemon's own
	// boot resolves one (resolveClaude). A proof that drives no Claude Code pane leaves it zero.
	// Such a spawn is then refused, as a daemon that resolved no Claude Code launch refuses it.
	claude    tmux.ClaudeLaunch
	home      string
	profile   string
	daemonURL string
	envoyURL  string
	natsURLs  []string
	// dispatchURL and dispatchTokenFile are the Dispatch every pane is told as DISPATCH_URL and
	// DISPATCH_TOKEN_FILE, as the tmux runtime tells a pane its daemon's configured Dispatch
	// (tmux.Options.DispatchURL): both or neither, and with neither a pane's Dispatch is off.
	dispatchURL, dispatchTokenFile string
	// overlays answers the Oh My Pi overlay files one claim's pane is told, in PI_CONFIG_FILES
	// order. A pane's overlays are the operator's (runtime.tmux.pi_config_files) and its role's
	// (role_config_files) in production; this proof routes each claim to a stand-in of its own, and
	// two claims of the proof share a role, so the choice is per claim here.
	overlays func(claim.Token) []string
	// environment is what a proof gives its panes beyond what a pane is told: the model key of a
	// proof whose panes call a real model, which reaches the pane's process and nothing else.
	environment []string
	// claimEnvironment is what a proof gives one claim's pane after environment, nil for none: a
	// Claude Code pane's own model endpoint. No other pane of the proof shares it.
	claimEnvironment func(claim.Token) []string
	// standsIn says whether the proof stands in for a claim's agent itself, nil for none. Such a
	// launch writes the claim's boot-token file as every launch does. Its process is a placeholder
	// (standInCommand) that runs no agent and no shim. The proof dials the worker stream with the
	// boot token Launches names and registers over the daemon's routes, as the package's
	// fake-runtime walks do. The placeholder gives the runtime a process to observe, stop and reap
	// as it does a pane's.
	standsIn func(claim.Token) bool
	conns    runtime.Conns
	stream   string
	// paneLogs is the directory each worker's stdout and stderr is written under, one file per
	// launch, kept for the run's evidence.
	paneLogs string
	// adoptWithin is the bound of an adoption of a claim's working copy, which AdoptWorkingCopy
	// then asks of the pane's own shim over the claim's connection, as the tmux runtime does
	// within slow_command_timeout_seconds. Zero, as every proof but adoption_delivery_live_test.go
	// leaves it, adopts nothing: those proofs' working directories are no jj workspace.
	adoptWithin time.Duration
	// gate answers, for one claim, a file each launch of that claim waits for before it starts the
	// shim: the launch's process runs from the start, a shell in the claim's own process group,
	// and execs the pane's command in its own place once the file is there, so the pid and the
	// start ticks the locator records are the shim's. "" starts the shim at once, and so does a
	// nil gate, every proof's but adoption_delivery_live_test.go's.
	gate func(claim.Token) string
	// secretFiles answers the files one launch writes under runtime.SecretsDir and names to its
	// pane beside the boot token's, which every launch writes and hands the shim (bootTokenFile,
	// agentCommand); nil writes the boot token's alone. The rig writes every other secret of the
	// spec (rigSecretFiles).
	secretFiles func(stateDir string, spec runtime.SpawnSpec) []runtime.SecretFile
	// stateHome answers the state home every pane of one claim keeps, nil for none. A launch then
	// makes it, tells its pane it as XDG_STATE_HOME, and ends what the pane's generation left
	// under it once the pane's process group has ended (endRoleProcesses). The rig keeps one for
	// each claim (rigRoleStateHome).
	stateHome func(stateDir string, token claim.Token) string

	mu      sync.Mutex
	panes   map[claim.Token]*localPane
	started []*localPane
	seq     int
	obs     chan runtime.Observation
	stopped bool
	// held is the claims a step has taken the hold over, by token (hold). It stands beside the
	// panes rather than on one, because what it holds back is everything this runtime would say
	// about the claim, and a pane that has been killed under it says the most.
	held map[claim.Token]*localHold
}

// newLocalRuntime builds the runtime and registers the cleanup that kills every process group it
// ever started: a proof that fails part way leaves no Oh My Pi running. Each worker's own output
// is written beside the daemon's log, in the directory the run's script keeps as its evidence
// (liveDaemonLogEnv), since the state directory goes with the test.
func newLocalRuntime(t *testing.T, stateDir, legion, omp, home, profile string) *localRuntime {
	t.Helper()
	logs := filepath.Join(stateDir, "panes")
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		logs = filepath.Join(filepath.Dir(daemonLog), "panes")
	}
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatalf("make the pane log directory %s: %v", logs, err)
	}
	r := &localRuntime{
		t: t, stateDir: stateDir, legion: legion, omp: omp, home: home, profile: profile,
		overlays: func(claim.Token) []string { return nil },
		paneLogs: logs, panes: map[claim.Token]*localPane{}, obs: make(chan runtime.Observation, 256),
		held: map[claim.Token]*localHold{},
	}
	t.Cleanup(r.killEverything)
	return r
}

// daemonOverrides is the daemon a proof boots over this runtime, and the one place that wiring is
// written. Its runtime factory hands the daemon's worker stream to this runtime and answers rt,
// which is this runtime or a proof's wrapper around it (sessionsRuntime). The API listener is the
// one the fixture holds (heldListen). The scripts of the panes' launcher directory exec this
// runtime's legion (paneLegion). Without it the boot writes its own executable there, this test
// binary. A pane's `jj`, where the boot writes one, then runs the package's tests. A proof adds
// what else its daemon needs to the overrides this answers.
func (r *localRuntime) daemonOverrides(rt runtime.Runtime) overrides {
	return overrides{
		runtime: func(_ context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
			_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
			r.conns, r.stream = listener, address
			return rt, nil
		},
		listen:     heldListen,
		paneLegion: r.legion,
	}
}

// localHoldDetail is what this runtime answers a read of a claim a step holds: a detail of its
// own, so the daemon's own line about that read names the hold rather than a process the test is
// standing in the way of.
const localHoldDetail = "a step of this proof holds the claim: the runtime is saying nothing about its process"

// localHold is one step's hold over one claim, which hold takes and release ends. While it
// stands this runtime tells the daemon nothing about that claim and answers every read of its
// process uncertain, which is the window a lifecycle refusal or a daemon restart leaves: a
// process died and no report of that death ever reached the daemon
// (claim_compaction_live_test.go's step 8, supervise.Claim.ProcessGone).
//
// swept counts the sweep's own reports the hold has dropped, which is how a step tells a pass
// has just run: a held claim's observation is this runtime's uncertain answer, where the pane's
// Wait goroutine reports the death itself, so the uncertain ones are the sweep's and nothing
// else's (observation, report, Observe).
type localHold struct {
	rt    *localRuntime
	token claim.Token
	swept int
}

// hold takes the hold over token. One claim is held once at a time: a second hold over the same
// claim would be two steps standing in each other's way, which no proof means to do.
func (r *localRuntime) hold(token claim.Token) *localHold {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.held[token]; taken {
		r.t.Fatalf("this runtime is held over %s already", token)
	}
	h := &localHold{rt: r, token: token}
	r.held[token] = h
	return h
}

// release puts the claim back to the truthful answers: a read of a killed process group answers
// gone from here on, and the sweep reports it. It is run twice over by a step that releases its
// hold and defers the release as well, so a second one does nothing.
func (h *localHold) release() {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	if held, ok := h.rt.held[h.token]; ok && held == h {
		delete(h.rt.held, h.token)
	}
}

// sweeps is how many of the observation sweep's own passes over the claim this hold has dropped.
func (h *localHold) sweeps() int {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	return h.swept
}

// holding is the hold over token, and nil when no step holds it.
func (r *localRuntime) holding(token claim.Token) *localHold {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[token]
}

// killProcessGroup SIGKILLs the whole process group of the pane loc names and waits for the
// child to end, which is a pane's process dying out from under the daemon: the shim, Oh My Pi
// and whatever Oh My Pi started go together, as they go under this runtime's own stop. It
// answers the pid it killed, and fails the step when loc names no process this runtime records
// as the claim's current one.
func (r *localRuntime) killProcessGroup(loc runtime.Locator) int {
	r.t.Helper()
	pane, ok := r.pane(loc)
	if !ok {
		r.t.Fatalf("this runtime records no process at %s for %s", loc.Incarnation, loc.Claim)
	}
	if err := syscall.Kill(-pane.pid, syscall.SIGKILL); err != nil {
		r.t.Fatalf("kill the process group of %s (pid %d): %v", loc.Claim, pane.pid, err)
	}
	if !waitGone(pane, localStopGrace) {
		r.t.Fatalf("the worker of %s (pid %d) did not end after SIGKILL; its log is %s", loc.Claim, pane.pid, pane.log)
	}
	return pane.pid
}

// killEverything SIGKILLs every process group this runtime started that is still alive. It runs
// from the test's cleanup, after the daemon has stopped, so nothing it kills is still being
// supervised.
func (r *localRuntime) killEverything() {
	r.mu.Lock()
	r.stopped = true
	started := slices.Clone(r.started)
	r.mu.Unlock()
	for _, pane := range started {
		_ = syscall.Kill(-pane.pid, syscall.SIGKILL)
	}
	for _, pane := range started {
		select {
		case <-pane.done:
		case <-time.After(10 * time.Second):
			r.t.Errorf("the worker of %s (pid %d) did not end after SIGKILL; its log is %s", pane.spec.Claim, pane.pid, pane.log)
		}
	}
}

// startedPanes is a copy of every launch this runtime made, oldest first, taken under its lock:
// each the pane it started, with the spec it was started from (its generation and boot token
// among it).
func (r *localRuntime) startedPanes() []*localPane {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.started)
}

// Launches is every spec this runtime was asked to start, in order, so a step can read which
// session a relaunch opened and what it was started from.
func (r *localRuntime) Launches() []runtime.SpawnSpec {
	panes := r.startedPanes()
	specs := make([]runtime.SpawnSpec, 0, len(panes))
	for _, pane := range panes {
		specs = append(specs, pane.spec)
	}
	return specs
}

// LaunchesOf is Launches narrowed to one claim.
func (r *localRuntime) LaunchesOf(token claim.Token) []runtime.SpawnSpec {
	var specs []runtime.SpawnSpec
	for _, spec := range r.Launches() {
		if spec.Claim == token {
			specs = append(specs, spec)
		}
	}
	return specs
}

// current is token's latest launch, and nil before its first.
func (r *localRuntime) current(token claim.Token) *localPane {
	for _, pane := range slices.Backward(r.startedPanes()) {
		if pane.spec.Claim == token {
			return pane
		}
	}
	return nil
}

// bootTokenOf is the claim and generation the launch that minted token was started for: what
// the relay names a connection by, since a boot token is a secret and is never printed.
func (r *localRuntime) bootTokenOf(token string) (claim.Token, uint64, bool) {
	for _, spec := range r.Launches() {
		if spec.BootToken == token {
			return spec.Claim, spec.Generation, true
		}
	}
	return "", 0, false
}

func (r *localRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.ResumeSessionFile != "" {
		return runtime.Locator{}, fmt.Errorf("spawn %s: a spec with a session file is Resume's", spec.Claim)
	}
	return r.launch(ctx, spec)
}

func (r *localRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if prev != nil {
		if err := r.awaitGone(ctx, *prev); err != nil {
			return runtime.Locator{}, err
		}
	}
	// The claim resumes the agent it recorded or none, as every runtime does: a session file that
	// is not there is a refusal, charged as any launch failure is.
	if spec.ResumeSessionFile != "" {
		if _, err := os.Stat(spec.ResumeSessionFile); err != nil {
			return runtime.Locator{}, fmt.Errorf("resume %s: the recorded session file is missing: %s", spec.Claim, spec.ResumeSessionFile)
		}
	}
	return r.launch(ctx, spec)
}

// launch starts one worker: its working directory and secret files written (the boot token's
// alone unless secretFiles names more), then its child in a process group of its own
// (agentCommand). A claim whose process still runs is refused, one claim and one process, as the
// tmux runtime refuses it.
func (r *localRuntime) launch(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := runtime.ValidateSpawnSpec(spec, nil); err != nil {
		return runtime.Locator{}, err
	}
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return runtime.Locator{}, fmt.Errorf("spawn %s: the proof's runtime has stopped", spec.Claim)
	}
	if live, ok := r.panes[spec.Claim]; ok && alive(live.pid) {
		r.mu.Unlock()
		return runtime.Locator{}, fmt.Errorf("spawn %s: its process (pid %d) still runs", spec.Claim, live.pid)
	}
	r.seq++
	seq := r.seq
	r.mu.Unlock()

	// The daemon's own controller works on no issue, so it runs in a window and a working
	// directory of its own, named as the tmux runtime names them (its controllerWindow): a locator
	// whose window is empty is one the store refuses to read back. Every other pane runs in the
	// issue's workspace that the tmux runtime gives it (tmux.WorkspaceDir).
	window, workDir := "controller", filepath.Join(r.stateDir, "controller")
	if spec.Role != claim.RoleController {
		dir, err := tmux.WorkspaceDir(r.stateDir, spec.Repository, spec.Issue)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: its working directory: %w", spec.Claim, err)
		}
		window, workDir = strings.ToLower(spec.Issue), dir
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: make its working directory: %w", spec.Claim, err)
	}
	boot := bootTokenFile(r.stateDir, spec)
	var others []runtime.SecretFile
	if r.secretFiles != nil {
		others = r.secretFiles(r.stateDir, spec)
	}
	files := append([]runtime.SecretFile{boot}, others...)
	if err := runtime.WriteSecretFiles(r.stateDir, files, paneuser.Modes{}); err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	promptFile, err := runtime.WriteSystemPrompt(r.stateDir, string(spec.Claim), prompt, paneuser.Modes{})
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	variables, err := tmux.PaneVariables(spec, tmux.PaneInputs{
		StateDir: r.stateDir, Workspace: workDir, DaemonURL: r.daemonURL, EnvoyURL: r.envoyURL,
		DispatchURL: r.dispatchURL, DispatchTokenFile: r.dispatchTokenFile,
		NATSURLs: r.natsURLs, RoleConfigFiles: r.overlays(spec.Claim),
	}, files)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	// This runtime makes each claim's working directory itself, as a pod does
	// (ProvisionsWorkspaces), so the daemon leaves a review role's recorded commits to it as it
	// leaves them to the Sandbox runtime (specs' reviewerEnvironment runs for a host workspace
	// alone). It tells them as a pod tells them (sandbox's agentEnv), so the legion tool's
	// submit_review sends the head the pane reviews (LEGION_REVIEW_HEAD).
	if spec.ReviewHead != "" {
		variables = append(variables, workspace.ReviewHeadEnv+"="+spec.ReviewHead, workspace.ReviewBaseEnv+"="+spec.ReviewBase)
	}

	argv, pairs, err := r.agentCommand(spec, boot, promptFile)
	if err != nil {
		return runtime.Locator{}, err
	}
	// A gated claim's launch waits for its gate's file in a shell that then becomes the shim
	// (exec), so the process the locator records is the shim's from the start (gate).
	if r.gate != nil {
		if gate := r.gate(spec.Claim); gate != "" {
			argv = append([]string{"/bin/sh", "-c", `while [ ! -e "$0" ]; do sleep 0.2; done; exec "$@"`, gate}, argv...)
		}
	}
	// With stateHome, each claim keeps a state home of its own, as the sandbox runtime gives each
	// role one (roleStateHome), so its Oh My Pi runs a worker-daemon broker of its own;
	// endRoleProcesses ends what the pane's generation left under it once the pane's process group
	// has ended. XDG_STATE_HOME comes after every pair a pane is told, the XDG directories among
	// them, so it is the one the pane reads.
	var stateHome string
	if r.stateHome != nil {
		stateHome = r.stateHome(r.stateDir, spec.Claim)
		if err := os.MkdirAll(stateHome, 0o700); err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: make its state home: %w", spec.Claim, err)
		}
	}
	logPath := filepath.Join(r.paneLogs, fmt.Sprintf("%s.%d.log", spec.Claim, seq))
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: open its log %s: %w", spec.Claim, logPath, err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = workDir
	cmd.Env = append(r.paneEnvironment(spec.Claim, variables, spec.Issue), pairs...)
	if stateHome != "" {
		cmd.Env = append(cmd.Env, "XDG_STATE_HOME="+stateHome)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own process group: one signal ends the shim, Oh My Pi and whatever Oh My Pi started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	pid := cmd.Process.Pid
	ticks, _, err := startTicks(pid)
	if err != nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		logFile.Close()
		return runtime.Locator{}, fmt.Errorf("spawn %s: read pid %d's start ticks: %w", spec.Claim, pid, err)
	}
	pane := &localPane{
		spec: spec, cmd: cmd, pid: pid, log: logPath, done: make(chan struct{}),
		locator: runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       spec.Claim,
			Incarnation: strconv.Itoa(pid) + ":" + strconv.FormatUint(ticks, 10),
			Tmux:        &runtime.TmuxLocator{Window: window, Pane: "%" + strconv.Itoa(pid)},
		},
	}
	r.mu.Lock()
	r.panes[spec.Claim] = pane
	r.started = append(r.started, pane)
	r.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		if stateHome != "" {
			if ended := endRoleProcesses(stateHome, spec.Generation); len(ended) > 0 {
				fmt.Fprintf(logFile, "rig: the process group ended; ended the %d processes of generation %d left under its state home %s, as the generation's namespace ends them: %v\n",
					len(ended), spec.Generation, stateHome, ended)
			}
		}
		logFile.Close()
		close(pane.done)
		r.report(runtime.Observation{Locator: pane.locator, Kind: runtime.Gone, At: time.Now(),
			Detail: "the worker's process group ended; its log is " + logPath})
	}()
	return pane.locator, nil
}

// bootTokenFile is the file a launch writes the spec's boot token to and names to its pane as
// LEGION_BOOT_TOKEN, under runtime.SecretsDir and named `<claim>`, as the tmux runtime names it.
func bootTokenFile(stateDir string, spec runtime.SpawnSpec) runtime.SecretFile {
	return runtime.SecretFile{
		Variable: "LEGION_BOOT_TOKEN",
		Path:     runtime.SecretFilePath(stateDir, string(spec.Claim)),
		Value:    spec.BootToken,
	}
}

// standInCommand is the placeholder process of a claim the proof stands in for (standsIn). It
// runs no agent and no shim, and lasts longer than any proof. So the runtime observes, stops and
// reaps it as it does a pane's process, and the claim's stop ends it.
var standInCommand = []string{"sleep", "86400"}

// agentCommand is the child one spawn runs, and the environment pairs that harness carries beyond
// what a pane is told. The child is the shim around the agent either way, as a pane runs it. A
// claim the proof stands in for runs the placeholder instead (standInCommand).
//
// On Oh My Pi the shim's argv names the Oh My Pi this runtime was given, which needs no shell. A
// resume of it carries the pair runtime.SessionExclusiveVariable, as tmux's ompLauncher gives a
// resumed pane, and no other launch carries it. On Claude Code the inner command is the one
// `internal/runtime/tmux`'s own launcher builds (claudeLauncher.Launch). That launch makes the
// claim's Claude Code directory, writes its MCP configuration and starts or continues its
// session. The inner command's words are already quoted for a pane's shell. So it is spliced after
// the shim's `--` unquoted, and the whole is run by `sh -c`, as shimShellCommand splices it into a
// pane's command. Launch's pairs are tmux's `-e NAME=VALUE` form, which this runtime has no tmux
// for. Each value is a pair of the child's own environment, after the ones a pane is told, as tmux
// puts them after the operator's.
func (r *localRuntime) agentCommand(spec runtime.SpawnSpec, bootToken runtime.SecretFile, promptFile string) (argv, pairs []string, err error) {
	if r.standsIn != nil && r.standsIn(spec.Claim) {
		return slices.Clone(standInCommand), nil, nil
	}
	if runtime.Of(spec.Backend) != runtime.BackendClaude {
		argv = []string{
			r.legion, "worker-shim",
			"--connect", r.stream,
			"--boot-token-file", bootToken.Path,
			"--", r.omp, "--mode", "rpc", "--append-system-prompt", promptFile,
		}
		if spec.ResumeSessionFile != "" {
			argv = slices.Insert(argv, len(argv)-4, "--resume="+spec.ResumeSessionFile)
			pairs = []string{runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}
		}
		return argv, pairs, nil
	}
	if r.claude.Binary == "" {
		return nil, nil, fmt.Errorf("spawn %s: its role runs on claude, and this proof gave the runtime no Claude Code launch", spec.Claim)
	}
	inner, tmuxPairs, err := tmux.NewClaudeLauncher(r.claude).Launch(spec, tmux.Host{StateDir: r.stateDir, Legion: r.legion}, promptFile)
	if err != nil {
		return nil, nil, err
	}
	for i := 0; i < len(tmuxPairs); i += 2 {
		if tmuxPairs[i] != "-e" || i+1 == len(tmuxPairs) {
			return nil, nil, fmt.Errorf("spawn %s: the Claude Code launch gave the pairs %q, which are no `-e NAME=VALUE` run", spec.Claim, tmuxPairs)
		}
		pairs = append(pairs, tmuxPairs[i+1])
	}
	command := shellprefix.Word(r.legion) + " worker-shim --connect " + shellprefix.Word(r.stream) +
		" --boot-token-file " + shellprefix.Word(bootToken.Path) + " -- " + inner
	return []string{"sh", "-c", command}, pairs, nil
}

// workDir is the working directory launch gives every pane of issue in repository (owner/name),
// the issue's workspace that the tmux runtime starts each of its panes in (tmux.WorkspaceDir): the
// roles of one issue share it, as they share the issue's jj workspace in a pod. A proof makes it
// ready before the first launch; a proof whose panes work a jj workspace adds it at this path
// before the daemon boots (adoption_delivery_live_test.go).
func (r *localRuntime) workDir(repository, issue string) string {
	r.t.Helper()
	repo, err := ghrepo.Parse("the proof's repository", repository)
	if err != nil {
		r.t.Fatal(err)
	}
	dir, err := tmux.WorkspaceDir(r.stateDir, repo, issue)
	if err != nil {
		r.t.Fatalf("the workspace of %s in %s: %v", issue, repository, err)
	}
	return dir
}

// paneEnvironment is the child's whole environment. It holds the variables a pane is told, and
// the PATH a pane is told (the daemon's launcher directory first, as workerbin.Path puts it). It
// holds the HOME and OMP_PROFILE that select the run's own Oh My Pi profile. Under tmux those
// reach a pane from the daemon's own environment through the tmux server. TMPDIR is outside the
// workspace so temporary files such as shell snapshots do not enter the pane's commits. The
// proof also supplies environment for all panes and claimEnvironment for this pane alone.
// Nothing of the test process's own environment rides through. This test runs
// inside a Legion pod, whose environment names that pod's workspace, daemon and credentials. A
// pane that inherited them would register with the wrong daemon.
func (r *localRuntime) paneEnvironment(token claim.Token, variables []string, issue string) []string {
	tmpDir := filepath.Join(r.stateDir, "tmp", issue)
	env := []string{
		"PATH=" + workerbin.Path(os.Getenv("PATH"), r.stateDir),
		"HOME=" + r.home,
		"OMP_PROFILE=" + r.profile,
		"TMPDIR=" + tmpDir,
		"LANG=C.UTF-8",
	}
	_ = os.MkdirAll(tmpDir, 0o700)
	env = append(env, r.environment...)
	if r.claimEnvironment != nil {
		env = append(env, r.claimEnvironment(token)...)
	}
	return append(env, variables...)
}

func (r *localRuntime) Suspend(ctx context.Context, loc runtime.Locator) error {
	return r.stop(ctx, loc)
}

func (r *localRuntime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	defer r.forget(k.Claim)
	if k.Locator == nil {
		return nil
	}
	return r.stop(ctx, *k.Locator)
}

// stop ends the locator's process: the shutdown frame over the claim's connection first, so the
// shim ends Oh My Pi itself, then SIGTERM and finally SIGKILL to the whole process group. A
// locator that no longer names the claim's current process is already stopped, and nothing is
// signalled for it.
func (r *localRuntime) stop(ctx context.Context, loc runtime.Locator) error {
	pane, ok := r.pane(loc)
	if !ok {
		return nil
	}
	if r.conns != nil {
		if conn, has := r.conns.Conn(loc.Claim); has {
			shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), localStopGrace)
			_ = conn.Shutdown(shutdown)
			cancel()
		}
	}
	if waitGone(pane, localStopGrace) {
		return nil
	}
	_ = syscall.Kill(-pane.pid, syscall.SIGTERM)
	if waitGone(pane, localStopGrace) {
		return nil
	}
	_ = syscall.Kill(-pane.pid, syscall.SIGKILL)
	if waitGone(pane, localStopGrace) {
		return nil
	}
	return fmt.Errorf("stop %s: pid %d is still running after SIGKILL", loc.Claim, pane.pid)
}

// awaitGone waits out the stop grace for prev's process, as a resume over a previous incarnation
// must before it starts a second one.
func (r *localRuntime) awaitGone(ctx context.Context, prev runtime.Locator) error {
	pane, ok := r.pane(prev)
	if !ok {
		return nil
	}
	if waitGone(pane, localStopGrace) {
		return nil
	}
	return fmt.Errorf("resume %s: its previous process (pid %d) is still running", prev.Claim, pane.pid)
}

func waitGone(pane *localPane, within time.Duration) bool {
	select {
	case <-pane.done:
		return true
	case <-time.After(within):
		return false
	}
}

// pane is the running pane loc names, and false when loc names no process this runtime still
// records as that claim's current one.
func (r *localRuntime) pane(loc runtime.Locator) (*localPane, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pane, ok := r.panes[loc.Claim]
	if !ok || pane.locator.Incarnation != loc.Incarnation {
		return nil, false
	}
	return pane, true
}

func (r *localRuntime) forget(token claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.panes, token)
}

func (r *localRuntime) Probe(_ context.Context, loc runtime.Locator) (runtime.Observation, error) {
	return r.observation(loc), nil
}

// observation is what this runtime can say about loc now: the process it recorded running, gone,
// or some other process on that pid — and, for a claim a step holds, nothing at all.
//
// The hold is read first, before the pane and before /proc, because what it holds back is every
// answer this runtime has about the claim. Uncertain is the one verdict that is no statement
// about a process: the machine records nothing of it and asks again at the probe interval
// (supervise's judge, ProcessUnanswered), which is exactly a daemon that has heard nothing of
// the death the step is about to kill the pane into (hold).
func (r *localRuntime) observation(loc runtime.Locator) runtime.Observation {
	now := time.Now()
	if r.holding(loc.Claim) != nil {
		return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: now, Detail: localHoldDetail}
	}
	pane, ok := r.pane(loc)
	if !ok {
		return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: now,
			Detail: "this runtime records no such process for the claim"}
	}
	pid, recordedTicks, err := parseLocalIncarnation(loc.Incarnation)
	if err != nil {
		return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: now, Detail: err.Error()}
	}
	ticks, running, err := startTicks(pid)
	switch {
	case err != nil:
		return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: now, Detail: err.Error()}
	case !running:
		return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: now, Detail: fmt.Sprintf("pid %d is gone", pid)}
	case ticks != recordedTicks:
		return runtime.Observation{Locator: loc, Kind: runtime.NotRecordedProcess, At: now,
			Detail: fmt.Sprintf("pid %d started at %d ticks, and the locator records %d", pid, ticks, recordedTicks)}
	}
	// A process that has exited but whose status this runtime has not reaped is a zombie, which
	// /proc still shows at its recorded start ticks: the Wait goroutine's channel is the one
	// reading that tells it from a live worker.
	select {
	case <-pane.done:
		return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: now, Detail: fmt.Sprintf("pid %d has exited", pid)}
	default:
		return runtime.Observation{Locator: loc, Kind: runtime.Alive, At: now}
	}
}

// Observe is the periodic sweep: every tracked process reported every interval, plus the Gone each
// Wait goroutine reports the moment its child ends. The channel it returns closes when ctx ends,
// as runtime.Runtime's Observe says: the daemon's stop waits for the goroutine that reads it
// (supervision.stop), and a channel that never closed would run every stop out to its whole budget
// (stopBudget). Reports go to the runtime's own buffer (obs), which outlives each call, so a daemon
// the rig restarts reads what the stopped one left unread.
func (r *localRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	go func() {
		ticker := time.NewTicker(localObserveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			r.mu.Lock()
			locators := make([]runtime.Locator, 0, len(r.panes))
			for _, pane := range r.panes {
				locators = append(locators, pane.locator)
			}
			r.mu.Unlock()
			for _, loc := range locators {
				r.report(r.observation(loc))
			}
		}
	}()
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case o := <-r.obs:
				select {
				case out <- o:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

// report puts one observation on the channel, dropping it when nothing is reading: an observation
// the supervisor missed is re-reported by the next sweep, and a blocked send would stall a Wait
// goroutine for the whole run.
//
// An observation of a claim a step holds is dropped too, and counted when it is the sweep's own
// (localHold.swept): while the hold stands neither the sweep nor a pane's Wait goroutine tells
// the daemon anything, so a process that dies under it dies unreported. The hold is read and
// the count raised in one section of the lock, so a release that lands between the two never
// leaves the count on a hold the runtime no longer holds.
func (r *localRuntime) report(o runtime.Observation) {
	r.mu.Lock()
	held := r.held[o.Locator.Claim]
	if held != nil && o.Kind == runtime.Uncertain {
		held.swept++
	}
	r.mu.Unlock()
	if held != nil {
		return
	}
	select {
	case r.obs <- o:
	default:
	}
}

// ReconcileOrphans ends every process this runtime started that no known claim names. Nothing it
// did not start is its own, so nothing else is ever killed here.
func (r *localRuntime) ReconcileOrphans(ctx context.Context, known []runtime.Known, _ time.Duration) error {
	for _, k := range known {
		if err := k.Validate(); err != nil {
			return fmt.Errorf("reconcile orphans: %w", err)
		}
	}
	r.mu.Lock()
	var orphans []runtime.Locator
	for token, pane := range r.panes {
		if !slices.ContainsFunc(known, func(k runtime.Known) bool { return k.Claim == token }) {
			orphans = append(orphans, pane.locator)
		}
	}
	r.mu.Unlock()
	for _, loc := range orphans {
		if err := r.stop(ctx, loc); err != nil {
			return err
		}
		r.forget(loc.Claim)
	}
	return nil
}

// AdoptWorkingCopy is nothing to do for a proof that leaves adoptWithin zero: its workers commit
// nothing, and their working directory is no jj workspace, so no update leaves an edit in any
// commit. A proof that sets it has the pane's own shim adopt the working copy over the claim's
// connection within that bound, naming the branch of the task whose working copy it is, as the
// tmux runtime has it (runtime/tmux's AdoptWorkingCopy), and answers the shim's account of it
// beside the error (runtime.Adoption). The recorded process must still run, since the connection
// is its, and a refusal wraps the connection's own, so the daemon reads the shim's refusal as the
// far side's answer (runtime.ErrAdoptRefused).
func (r *localRuntime) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) (runtime.Adoption, error) {
	if r.adoptWithin <= 0 {
		return runtime.Adoption{}, nil
	}
	if observed := r.observation(loc); observed.Kind != runtime.Alive {
		return runtime.Adoption{}, fmt.Errorf("adopt %s's working copy: its recorded process is %s: %s", loc.Claim, observed.Kind, observed.Detail)
	}
	if r.conns == nil {
		return runtime.Adoption{}, fmt.Errorf("adopt %s's working copy: the daemon handed this runtime no connection directory", loc.Claim)
	}
	conn, ok := r.conns.Conn(loc.Claim)
	if !ok {
		return runtime.Adoption{}, fmt.Errorf("adopt %s's working copy: the claim has no connection to ask over", loc.Claim)
	}
	adoption, err := conn.AdoptWorkingCopy(ctx, id, branch, r.adoptWithin)
	if err != nil {
		return adoption, fmt.Errorf("adopt %s's working copy for %s <%s>: %w", loc.Claim, id.Name, id.Email, err)
	}
	return adoption, nil
}

// StartAtBranch is nothing to do, for the reason AdoptWorkingCopy is: this proof's working
// directory is no jj workspace, and no next change of its issue is started.
func (r *localRuntime) StartAtBranch(context.Context, runtime.Locator, runtime.StartAt) (runtime.StartedAt, error) {
	return runtime.StartedAt{}, nil
}

// ProvisionsWorkspaces answers true, as the Sandbox runtime does, so the daemon clones no
// repository on its host; launch makes each claim's working directory.
func (r *localRuntime) ProvisionsWorkspaces() bool { return true }

// ProvisionBound is zero: the child starts the agent at once, as a tmux pane does.
func (r *localRuntime) ProvisionBound() time.Duration { return 0 }

// LaunchBound is zero: a launch is a local fork and exec that states no bound of its own, as a
// tmux pane start does.
func (r *localRuntime) LaunchBound() time.Duration { return 0 }

// PodDrift answers nothing: a child process group shares no place fixed at its creation.
func (r *localRuntime) PodDrift(context.Context, runtime.Known) (runtime.DriftReasons, error) {
	return nil, nil
}

// PodRepository answers "": a child process group was built from no repository, and the
// workspace it works is the daemon's own host directory.
func (r *localRuntime) PodRepository(context.Context, runtime.Known) (string, error) {
	return "", nil
}

// ReplacePod has no place to replace.
func (r *localRuntime) ReplacePod(context.Context, runtime.Known, func(context.Context) error) error {
	return nil
}

// CleanupTree holds nothing per tree.
func (r *localRuntime) CleanupTree(context.Context, string) error { return nil }

// parseLocalIncarnation reads the `<pid>:<start ticks>` an incarnation is, as the tmux runtime
// spells it.
func parseLocalIncarnation(s string) (pid int, ticks uint64, err error) {
	pidText, ticksText, ok := strings.Cut(s, ":")
	pid, pidErr := strconv.Atoi(pidText)
	ticks, ticksErr := strconv.ParseUint(ticksText, 10, 64)
	if !ok || pidErr != nil || ticksErr != nil || pid <= 0 {
		return 0, 0, fmt.Errorf("incarnation %q is not <pid>:<start ticks>", s)
	}
	return pid, ticks, nil
}

// startTicks is pid's start ticks — field 22 of /proc/<pid>/stat, counted after the parenthesised
// command name, which may itself hold spaces and brackets — or running=false when the process is
// gone.
func startTicks(pid int) (ticks uint64, running bool, err error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, err
	}
	_, rest, ok := strings.Cut(string(stat), ") ")
	if !ok {
		return 0, false, fmt.Errorf("malformed /proc/%d/stat line: %s", pid, strings.TrimSpace(string(stat)))
	}
	// Field 3 (state) onwards, so starttime (field 22) is index 22-3.
	fields := strings.Fields(rest)
	const starttime = 22 - 3
	if len(fields) <= starttime {
		return 0, false, fmt.Errorf("malformed /proc/%d/stat line (no starttime field)", pid)
	}
	if ticks, err = strconv.ParseUint(fields[starttime], 10, 64); err != nil {
		return 0, false, fmt.Errorf("malformed /proc/%d/stat starttime: %w", pid, err)
	}
	return ticks, true, nil
}

// alive is whether pid names a process at all.
func alive(pid int) bool {
	_, running, err := startTicks(pid)
	return err == nil && running
}
