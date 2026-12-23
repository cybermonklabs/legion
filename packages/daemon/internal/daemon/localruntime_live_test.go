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
//     repository on its host; this runtime makes the claim's working directory itself.
//   - PodDrift, ReplacePod and CleanupTree hold nothing per place or per tree, so each answers
//     as a process-only runtime answers: no drift, nothing to replace, nothing to delete.
//
// Every child is started in a process group of its own (Setpgid), and every stop signals that
// group. So the agent and the shim go together. A failed or finished run leaves no child behind:
// the test's cleanup kills every group the runtime ever started, whatever the proof did.
//
// Two things here are a step's rather than a runtime's, and both are of that process group: a
// step kills one out from under the daemon (killProcessGroup), and a step holds the runtime's
// own reports of one claim back while it does (hold), so the death reaches the daemon through
// nothing but the read it makes at the request. claim_compaction_live_test.go's step 8 is what
// they are for.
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

const localStopGrace = 15 * time.Second

const localObserveInterval = 2 * time.Second

type localPane struct {
	spec    runtime.SpawnSpec
	cmd     *exec.Cmd
	locator runtime.Locator
	pid     int
	log     string
	done    chan struct{}
}

func (p *localPane) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

type localRuntime struct {
	t                              *testing.T
	stateDir                       string
	legion                         string
	omp                            string
	claude                         tmux.ClaudeLaunch
	home                           string
	profile                        string
	daemonURL                      string
	envoyURL                       string
	natsURLs                       []string
	dispatchURL, dispatchTokenFile string
	overlays                       func(claim.Token) []string
	environment                    []string
	claimEnvironment               func(claim.Token) []string
	standsIn                       func(claim.Token) bool
	conns                          runtime.Conns
	stream                         string
	paneLogs                       string
	secretFiles                    func(stateDir string, spec runtime.SpawnSpec) []runtime.SecretFile
	stateHome                      func(stateDir string, token claim.Token) string

	mu      sync.Mutex
	panes   map[claim.Token]*localPane
	started []*localPane
	seq     int
	obs     chan runtime.Observation
	stopped bool
	held    map[claim.Token]*localHold
}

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

func (r *localRuntime) daemonOverrides(rt runtime.Runtime) overrides {
	return overrides{
		runtime: func(_ context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
			_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store, _ func() []ghrepo.Repository, _ func() bool) (runtime.Runtime, error) {
			r.conns, r.stream = listener, address
			return rt, nil
		},
		listen:     heldListen,
		paneLegion: r.legion,
	}
}

const localHoldDetail = "a step of this proof holds the claim: the runtime is saying nothing about its process"

type localHold struct {
	rt    *localRuntime
	token claim.Token
	swept int
}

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

func (h *localHold) release() {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	if held, ok := h.rt.held[h.token]; ok && held == h {
		delete(h.rt.held, h.token)
	}
}

func (h *localHold) sweeps() int {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	return h.swept
}

func (r *localRuntime) holding(token claim.Token) *localHold {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[token]
}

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

func (r *localRuntime) current(token claim.Token) *localPane {
	for _, pane := range slices.Backward(r.startedPanes()) {
		if pane.spec.Claim == token {
			return pane
		}
	}
	return nil
}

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
	if spec.ResumeSessionFile != "" {
		if _, err := os.Stat(spec.ResumeSessionFile); err != nil {
			return runtime.Locator{}, fmt.Errorf("resume %s: the recorded session file is missing: %s", spec.Claim, spec.ResumeSessionFile)
		}
	}
	return r.launch(ctx, spec)
}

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
	if spec.ReviewHead != "" {
		variables = append(variables, workspace.ReviewHeadEnv+"="+spec.ReviewHead, workspace.ReviewBaseEnv+"="+spec.ReviewBase)
	}

	argv, pairs, err := r.agentCommand(spec, boot, promptFile)
	if err != nil {
		return runtime.Locator{}, err
	}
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

func bootTokenFile(stateDir string, spec runtime.SpawnSpec) runtime.SecretFile {
	return runtime.SecretFile{
		Variable: "LEGION_BOOT_TOKEN",
		Path:     runtime.SecretFilePath(stateDir, string(spec.Claim)),
		Value:    spec.BootToken,
	}
}

var standInCommand = []string{"sleep", "86400"}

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

func parseLocalIncarnation(s string) (pid int, ticks uint64, err error) {
	pidText, ticksText, ok := strings.Cut(s, ":")
	pid, pidErr := strconv.Atoi(pidText)
	ticks, ticksErr := strconv.ParseUint(ticksText, 10, 64)
	if !ok || pidErr != nil || ticksErr != nil || pid <= 0 {
		return 0, 0, fmt.Errorf("incarnation %q is not <pid>:<start ticks>", s)
	}
	return pid, ticks, nil
}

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

func alive(pid int) bool {
	_, running, err := startTicks(pid)
	return err == nil && running
}
