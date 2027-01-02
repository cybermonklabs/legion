//go:build e2e

package daemon

import (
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
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const localStopGrace = 15 * time.Second

const localObserveInterval = 2 * time.Second

type localPane struct {
	taskScope   runtime.TaskScopeConn
	spec        runtime.SpawnSpec
	cmd         *exec.Cmd
	locator     runtime.Locator
	pid         int
	log         string
	standIn     bool
	launcherDir string
	done        chan struct{}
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
	signaled                       func(pid int, sig syscall.Signal)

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

type localLauncherRuntime struct {
	*localRuntime
	launcherconn.Agents
	launchers   *launcherconn.Launchers
	adapter     string
	toolServers func(claim.Role, string) []shimwire.LauncherToolServer
	ready       chan struct{}
}

func newLocalLauncherRuntime(r *localRuntime, adapter string, log *slog.Logger) *localLauncherRuntime {
	launchers := launcherconn.New(nil, nil, log)
	return &localLauncherRuntime{localRuntime: r, Agents: launchers.Agents(), launchers: launchers,
		adapter: adapter, ready: make(chan struct{})}
}

func (r *localLauncherRuntime) overrides() overrides {
	o := r.daemonOverrides(r)
	open := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		keys := api.NewBootTokens(st)
		listener.SetLauncherResolver(func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
			select {
			case <-r.ready:
			case <-ctx.Done():
				return nil, shimwire.LauncherHelloAck{}, "the fixture daemon stopped"
			}
			read, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), localStopGrace)
			defer cancel()
			key, known, err := keys.Resolve(read, hello.Token)
			loc := runtime.Locator{Claim: key.Claim, Tmux: &runtime.TmuxLocator{Generation: key.Generation}}
			if err != nil || !known || key.Stale || loc.LauncherID() != hello.PodUID {
				return nil, shimwire.LauncherHelloAck{}, "the fixture launcher does not hold this claim's current boot key"
			}
			issue, _ := key.Claim.Issue()
			return r.launchers.Accept(key.Claim, issue, time.Time{}, hello), shimwire.LauncherHelloAck{AgentRuns: true}, ""
		})
		return open(ctx, listener, address, apps, roleApps, repository, st, cached, held)
	}
	o.bootAgentRuns = func(runs *taskwayRuns) {
		r.launchers.AgentRuns = runs
		close(r.ready)
	}
	return o
}

func (r *localLauncherRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.AgentProgram == "" || spec.ResumeSessionFile != "" {
		return r.localRuntime.Spawn(ctx, spec)
	}
	return r.launchWith(ctx, spec, r)
}

func (r *localLauncherRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.resumeWith(ctx, prev, spec, r)
}

func (r *localLauncherRuntime) FindTaskProcess(_ context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	p := r.current(token)
	if p == nil || p.spec.Generation != generation {
		return runtime.Locator{}, false, nil
	}
	return p.locator, p.running(), nil
}

func (r *localLauncherRuntime) UnansweredReports(loc runtime.Locator) (int, bool) {
	state, connected := r.launchers.State(loc.Claim, loc.LauncherID())
	return state.UnansweredReports, connected && !state.UnsentReportsUnknown
}

func (r *localLauncherRuntime) startProgram(ctx context.Context, pane *localPane, prompt, dir string, env []string) error {
	spec := pane.spec
	state := filepath.Join(pane.launcherDir, "state")
	launch, err := r.launchers.Await(ctx, spec.Claim, pane.locator.LauncherID())
	if err != nil {
		return err
	}
	text, err := os.ReadFile(prompt)
	if err != nil {
		return err
	}
	role := spec.ServesAs
	if role == "" {
		role = spec.Role
	}
	conversation := spec.ResumeSession
	if conversation == "" {
		conversation = spec.ResumeSessionID
	}
	configDir := filepath.Join(state, "claude")
	var servers []shimwire.LauncherToolServer
	if r.toolServers != nil {
		servers = r.toolServers(spec.Role, configDir)
	}
	return r.launchers.Start(ctx, spec.Claim, launch, shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(spec.Generation, 10), Generation: spec.Generation, Claim: string(spec.Claim),
		Argv: []string{r.adapter}, TaskScope: spec.TaskScope, Files: map[string]string{"role.md": string(text)},
		Env: append(env, "XDG_STATE_HOME="+state, "CLAUDE_CONFIG_DIR="+configDir),
		Agent: &shimwire.LauncherAgentOrder{Program: spec.AgentProgram, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(role),
			Directory: dir, Conversation: conversation, Executable: "/bin/true", SkillInstaller: "/bin/true", Model: spec.Model,
			ToolServers:  servers,
			RoleTextFile: filepath.Join(pane.launcherDir, shimwire.GenerationDir(spec.Generation), "role.md")},
	})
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
		if pane.launcherDir != "" {
			if pane.running() {
				_ = r.stop(context.Background(), pane.locator)
			}
		} else {
			_ = syscall.Kill(-pane.pid, syscall.SIGKILL)
		}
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

func (r *localRuntime) Launches() []runtime.SpawnSpec {
	panes := r.startedPanes()
	specs := make([]runtime.SpawnSpec, 0, len(panes))
	for _, pane := range panes {
		specs = append(specs, pane.spec)
	}
	return specs
}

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
	return r.resumeWith(ctx, prev, spec, nil)
}

func (r *localRuntime) resumeWith(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec, acp *localLauncherRuntime) (runtime.Locator, error) {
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
	return r.launchWith(ctx, spec, acp)
}

func (r *localRuntime) launch(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.launchWith(ctx, spec, nil)
}

func (r *localRuntime) launchWith(ctx context.Context, spec runtime.SpawnSpec, acp *localLauncherRuntime) (runtime.Locator, error) {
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
	settingsFile, err := runtime.WriteOMPWorkerSettings(r.stateDir, spec, paneuser.Modes{})
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	variables, err := tmux.PaneVariables(spec, tmux.PaneInputs{
		StateDir: r.stateDir, Workspace: workDir, DaemonURL: r.daemonURL, EnvoyURL: r.envoyURL, OMPSettingsFile: settingsFile,
		DispatchURL: r.dispatchURL, DispatchTokenFile: r.dispatchTokenFile,
		NATSURLs: r.natsURLs, RoleConfigFiles: r.overlays(spec.Claim),
	}, files)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	if spec.ReviewHead != "" {
		variables = append(variables, workspace.ReviewHeadEnv+"="+spec.ReviewHead, workspace.ReviewBaseEnv+"="+spec.ReviewBase)
	}

	byCommand := acp != nil && spec.AgentProgram != ""
	standIn := !byCommand && r.standsIn != nil && r.standsIn(spec.Claim)
	argv, pairs := slices.Clone(standInCommand), []string(nil)
	var launcherDir string
	var launcherGeneration uint64
	switch {
	case byCommand:
		launcherDir = filepath.Join(r.stateDir, "a"+strconv.Itoa(seq))
		if err := os.Mkdir(launcherDir, 0o700); err != nil {
			return runtime.Locator{}, fmt.Errorf("make the fixture launcher's directory: %w", err)
		}
		launcherGeneration = spec.Generation
		loc := runtime.Locator{Claim: spec.Claim, Tmux: &runtime.TmuxLocator{Generation: launcherGeneration}}
		argv = []string{r.legion, "worker-shim", "launcher", "--connect", r.stream, "--token-file", boot.Path,
			"--role", string(spec.Role), "--sandbox", "fixture", "--pod-uid", loc.LauncherID(),
			"--private-dir", launcherDir, "--reap-orphans", "--stop-grace", "2s"}
	case !standIn:
		if argv, pairs, err = r.agentCommand(spec, boot, promptFile); err != nil {
			return runtime.Locator{}, err
		}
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
		spec: spec, cmd: cmd, pid: pid, log: logPath, standIn: standIn, done: make(chan struct{}), launcherDir: launcherDir,
		locator: runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       spec.Claim,
			Incarnation: strconv.Itoa(pid) + ":" + strconv.FormatUint(ticks, 10),
			Tmux:        &runtime.TmuxLocator{Window: window, Pane: "%" + strconv.Itoa(pid), Generation: launcherGeneration},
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
	if byCommand {
		start, cancel := context.WithTimeout(ctx, localStopGrace)
		defer cancel()
		if err := acp.startProgram(start, pane, promptFile, workDir, cmd.Env); err != nil {
			return runtime.Locator{}, errors.Join(err, r.stop(ctx, pane.locator))
		}
	}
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
	if runtime.Of(spec.Backend) != runtime.BackendClaude {
		argv = []string{
			r.legion, "worker-shim",
			"--connect", r.stream,
			"--boot-token-file", bootToken.Path,
			"--", r.omp, "--model", spec.OhMyPiModel(), "--mode", "rpc", "--append-system-prompt", promptFile,
		}
		if spec.TaskScope {
			argv = slices.Insert(argv, 6, "--"+shimwire.TaskScopeFlag)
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
	command := "exec " + shellprefix.Word(r.legion) + " worker-shim --connect " + shellprefix.Word(r.stream) +
		" --boot-token-file " + shellprefix.Word(bootToken.Path)
	if spec.TaskScope {
		command += " --" + shimwire.TaskScopeFlag
	}
	command += " -- " + inner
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

func (r *localRuntime) TrackTaskScope(_ context.Context, loc runtime.Locator, generation uint64) error {
	pane, ok := r.pane(loc)
	if !ok || pane.spec.Generation != generation {
		return fmt.Errorf("no fixture process for %s generation %d", loc.Claim, generation)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if pane.taskScope != nil {
		return nil
	}
	conn, ok := r.conns.Conn(loc.Claim)
	if !ok {
		return fmt.Errorf("no fixture worker stream for %s", loc.Claim)
	}
	peer, ok := conn.(runtime.TaskScopeConn)
	if !ok {
		return fmt.Errorf("no fixture worker stream proof for %s", loc.Claim)
	}
	pid, gen, err := peer.TaskScopePeer()
	if err != nil || pid != pane.pid || gen != generation {
		return fmt.Errorf("wrong fixture worker for %s generation %d: pid=%d, generation=%d, %v", loc.Claim, generation, pid, gen, err)
	}
	pane.taskScope = peer
	return nil
}

func (r *localRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if err := r.TrackTaskScope(ctx, loc, generation); err != nil {
		return err
	}
	pane, ok := r.pane(loc)
	if !ok {
		return fmt.Errorf("lost the fixture's exact process for %s", loc.Claim)
	}
	if err := r.stop(ctx, loc); err != nil {
		return err
	}
	if !pane.taskScope.TaskScopeEnded(ctx) {
		return fmt.Errorf("the fixture has no scope end proof for %s generation %d", loc.Claim, generation)
	}
	return nil
}

func (r *localRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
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
	if pane.launcherDir == "" {
		if r.conns != nil {
			if conn, has := r.conns.Conn(loc.Claim); has {
				shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), localStopGrace)
				_ = conn.Shutdown(shutdown)
				cancel()
			}
		}
		if pane.standIn {
			if !pane.running() {
				return nil
			}
		} else if waitGone(pane, localStopGrace) {
			return nil
		}
	} else if !pane.running() {
		return nil
	}
	_ = r.kill(-pane.pid, syscall.SIGTERM)
	if waitGone(pane, localStopGrace) {
		return nil
	}
	_ = r.kill(-pane.pid, syscall.SIGKILL)
	if waitGone(pane, localStopGrace) {
		return nil
	}
	return fmt.Errorf("stop %s: pid %d is still running after SIGKILL", loc.Claim, pane.pid)
}

func (r *localRuntime) kill(pid int, sig syscall.Signal) error {
	if r.signaled != nil {
		r.signaled(pid, sig)
	}
	return syscall.Kill(pid, sig)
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

func (r *localRuntime) ProvisionsWorkspaces() bool { return true }

func (r *localRuntime) ProvisionBound() time.Duration { return 0 }

func (r *localRuntime) LaunchBound() time.Duration { return 0 }

func (r *localRuntime) PodDrift(context.Context, runtime.Known) (runtime.DriftReasons, error) {
	return nil, nil
}

func (r *localRuntime) PodRepository(context.Context, runtime.Known) (string, error) {
	return "", nil
}

func (r *localRuntime) ReplacePod(context.Context, runtime.Known, func(context.Context) error) error {
	return nil
}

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

type stopProofShutdown struct {
	claim claim.Token
	at    time.Time
}

type stopProofSignal struct {
	pid int
	sig syscall.Signal
	at  time.Time
}

type stopProofRecorder struct {
	mu        sync.Mutex
	shutdowns []stopProofShutdown
	signals   []stopProofSignal
}

func (c *stopProofRecorder) Conn(token claim.Token) (runtime.Conn, bool) {
	return stopProofConn{recorder: c, token: token}, true
}

func (c *stopProofRecorder) signaled(pid int, sig syscall.Signal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signals = append(c.signals, stopProofSignal{pid: pid, sig: sig, at: time.Now()})
}

func (c *stopProofRecorder) recorded() ([]stopProofShutdown, []stopProofSignal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.shutdowns), slices.Clone(c.signals)
}

type stopProofConn struct {
	runtime.Conn
	recorder *stopProofRecorder
	token    claim.Token
}

func (c stopProofConn) Shutdown(context.Context) error {
	c.recorder.mu.Lock()
	defer c.recorder.mu.Unlock()
	c.recorder.shutdowns = append(c.recorder.shutdowns, stopProofShutdown{claim: c.token, at: time.Now()})
	return nil
}

func newStopProofRuntime(t *testing.T) (r *localRuntime, recorder *stopProofRecorder, dir string) {
	t.Helper()
	dir = t.TempDir()
	r = newLocalRuntime(t, filepath.Join(dir, "state"), "", "", filepath.Join(dir, "home"), "")
	recorder = &stopProofRecorder{}
	r.conns, r.signaled = recorder, recorder.signaled
	return r, recorder, dir
}

func spawnStopProofPane(t *testing.T, r *localRuntime, dir, issue string) (runtime.Locator, *localPane) {
	t.Helper()
	prompt := filepath.Join(dir, "architect.md")
	if err := os.WriteFile(prompt, []byte("An architect of the stop proof.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	loc, err := r.Spawn(t.Context(), runtime.SpawnSpec{Claim: token, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleArchitect, Generation: 1, BootToken: "boot", Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}}})
	if err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	pane, ok := r.pane(loc)
	if !ok {
		t.Fatalf("the runtime holds no pane for %s after its spawn", token)
	}
	if !pane.running() {
		t.Fatalf("the pane of %s ended before its stop; its log is %s", token, pane.log)
	}
	return loc, pane
}

func stopProofSIGTERM(t *testing.T, loc runtime.Locator, pane *localPane, recorder *stopProofRecorder) time.Duration {
	t.Helper()
	shutdowns, signals := recorder.recorded()
	if len(shutdowns) != 1 || shutdowns[0].claim != loc.Claim {
		t.Fatalf("the stop sent the shutdown requests %+v; want one, to %s", shutdowns, loc.Claim)
	}
	if len(signals) != 1 || signals[0].pid != -pane.pid || signals[0].sig != syscall.SIGTERM {
		t.Fatalf("the stop sent the signals %+v; want one SIGTERM, to the process group %d; the pane ended with %v; its log is %s",
			signals, -pane.pid, pane.cmd.ProcessState, pane.log)
	}
	if status, ok := pane.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("the pane of %s (pid %d) ended with %v; want an end on SIGTERM", loc.Claim, pane.pid, pane.cmd.ProcessState)
	}
	return signals[0].at.Sub(shutdowns[0].at)
}

// TestTheLocalRuntimeGivesAStandInNoStopGrace proves a stop of a stand-in sends the shutdown
// request and then SIGTERM without the wait of localStopGrace: standInCommand only sleeps, so no
// shutdown request ends it.
func TestTheLocalRuntimeGivesAStandInNoStopGrace(t *testing.T) {
	t.Parallel()
	r, recorder, dir := newStopProofRuntime(t)
	r.standsIn = func(claim.Token) bool { return true }
	loc, pane := spawnStopProofPane(t, r, dir, "LEGION-1")

	if err := r.Stop(t.Context(), loc); err != nil {
		t.Fatalf("stop the stand-in: %v", err)
	}
	if gap := stopProofSIGTERM(t, loc, pane, recorder); gap < 0 || gap >= time.Second {
		t.Fatalf("the stop sent the stand-in %s SIGTERM %s after its shutdown request; want it at once, as %v never exits on that request",
			loc.Claim, gap.Round(time.Millisecond), standInCommand)
	}
}

// TestTheLocalRuntimeGivesAnAgentItsStopGrace proves a stop of a pane that is not a stand-in sends
// the shutdown request and sends SIGTERM only when localStopGrace has passed since that request.
func TestTheLocalRuntimeGivesAnAgentItsStopGrace(t *testing.T) {
	t.Parallel()
	r, recorder, dir := newStopProofRuntime(t)
	agent := filepath.Join(dir, "agent")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\nexec sleep 86400\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.legion = agent
	loc, pane := spawnStopProofPane(t, r, dir, "LEGION-2")

	if err := r.Stop(t.Context(), loc); err != nil {
		t.Fatalf("stop the agent: %v", err)
	}
	if gap := stopProofSIGTERM(t, loc, pane, recorder); gap < localStopGrace {
		t.Fatalf("the stop sent the agent %s SIGTERM %s after its shutdown request, before its stop grace of %s ended",
			loc.Claim, gap.Round(time.Millisecond), localStopGrace)
	}
}
