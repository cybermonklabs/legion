package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var agentPrograms = []string{shimwire.AgentProgramClaudeCode, shimwire.AgentProgramCodex, shimwire.AgentProgramOhMyPi}

func (m *manager) agentRunner() func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon, agentrun.Dispatch) error {
	if m.cfg.runAgent != nil {
		return m.cfg.runAgent
	}
	return agentrun.Run
}

const (
	agentSocketFile  = "agent.sock"
	agentClientsFile = "acp.sock"
	agentJournalDir  = "agent/journal"
	agentSavedDir    = "agent/saved"
	agentConfigDir   = "claude"
	codexHomeDir     = "codex"
	paneRoleFilesDir = "legion"
)

// agentEndBound is how long the launcher waits, after an order to end the run, for the runner to send
// its last ends and to return. The runner itself keeps to twelve seconds. A program that gets time to end has that
// time on top. A run whose program ended by itself has no such limit: its runner returns when Dispatch has answered
// each saved report and each wait that counts.
const agentEndBound = 15 * time.Second

// ompEnds is how long Oh My Pi may take to end. In at most ten seconds it stores what it has not stored yet, and
// gives the lease of its conversation back. After a kill the lease holds for 30 more seconds, and the next start
// waits for it. The other programs keep nothing that a kill can lose.
const ompEnds = 12 * time.Second

const reportsAgain = 5 * time.Second

var errNoAgentRuns = errors.New("the daemon of this connection does not take the lines of an agent run")

type agentProcess struct {
	m      *manager
	cmd    *roleProcess
	active *child
	in     *os.File
	out    *os.File
	once   sync.Once
	ended  chan struct{}
	err    error
}

func (p *agentProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *agentProcess) Write(b []byte) (int, error) { return p.in.Write(b) }

func (p *agentProcess) Close() error {
	return errors.Join(p.in.Close(), p.out.Close())
}

// Wait waits for the role's first process. The launcher's own wait goroutine reads the end from
// here, so that one wait serves both.
func (p *agentProcess) Wait() error {
	p.once.Do(func() {
		p.err = p.cmd.cmd.Wait()
		close(p.ended)
	})
	<-p.ended
	return p.err
}

// End ends every process of the role, also one that outlived the program, as a stop does. First it gives a
// program that needs it the time to end by itself. It returns nil only when nothing of the role is left. In a microVM the launcher holds the role's user
// namespace and sweeps it; outside one role-init is the init of a PID namespace of its own, so its
// end ends the role with it. With no namespaces at all the launcher ends every process below itself
// (endScope), or without Config.ReapOrphans the program's group alone.
func (p *agentProcess) End(ctx context.Context) error {
	active := p.active
	if active.process == nil {
		return errors.New("the agent program has no process, so nothing of it was ended")
	}
	_ = active.process.Signal(os.Interrupt)
	if active.ends > 0 {
		go func() { _ = p.Wait() }()
		select {
		case <-p.ended:
		case <-ctx.Done():
		case <-time.After(active.ends):
			p.m.logf("launcher: generation %d of role %s: the agent program still runs %s after the order to end, and is killed", active.generation, p.m.role, active.ends)
		}
	}
	if p.m.seesTheEnd() {
		return p.m.endScope(active.generation)
	}
	go func() { _ = p.Wait() }()
	if p.m.namespaced {
		_ = active.process.Kill()
		return goneWithin(ctx, active.pid, fmt.Sprintf("role-init %d of the agent program", active.pid))
	}
	_ = syscall.Kill(-active.pid, syscall.SIGKILL)
	return goneWithin(ctx, -active.pid, fmt.Sprintf("the process group %d of the agent program", active.pid))
}

func goneWithin(ctx context.Context, target int, what string) error {
	for {
		if err := syscall.Kill(target, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s still runs", what)
		case <-time.After(namespaceReapPoll):
		}
	}
}

type agentHost struct {
	m          *manager
	generation uint64
	active     *child
}

func (h *agentHost) start(cmd agentrun.Command) (*roleProcess, *os.File, *os.File, error) {
	process, err := h.m.command(shimwire.LauncherStart{Generation: h.generation, Argv: cmd.Argv}, cmd.Environment, h.active.agent != "")
	if err != nil {
		return nil, nil, nil, err
	}
	process.cmd.Dir = roleCommandStartDir(cmd)
	toProgram, write, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the pipe to the agent program: %w", err)
	}
	read, fromProgram, err := os.Pipe()
	if err != nil {
		_, _ = toProgram.Close(), write.Close()
		return nil, nil, nil, fmt.Errorf("the pipe from the agent program: %w", err)
	}
	process.cmd.Stdin, process.cmd.Stdout = toProgram, fromProgram
	return process, write, read, nil
}

// Start starts the agent program and gives the runner its input and its output. It starts it as a
// generation of the role starts, under the manager's own lock: a stop that came first ends it here,
// the launcher's own reaper cannot take it before the manager names it, and in a microVM the
// launcher holds the role's user namespace, which is the only handle by which it reaches every
// process of the role afterwards. The run is the launcher's child as soon as this returns.
func (h *agentHost) Start(ctx context.Context, cmd agentrun.Command) (agentrun.Process, error) {
	process, write, read, err := h.start(cmd)
	if err != nil {
		return nil, err
	}
	closePipes := func() {
		_, _ = write.Close(), read.Close()
		for _, held := range []any{process.cmd.Stdin, process.cmd.Stdout} {
			if file, ok := held.(*os.File); ok {
				_ = file.Close()
			}
		}
	}
	running := &agentProcess{m: h.m, cmd: process, active: h.active, in: write, out: read, ended: make(chan struct{})}
	h.m.mu.Lock()
	if err := h.refusalLocked(ctx); err != nil {
		h.m.mu.Unlock()
		closePipes()
		if process.status != nil {
			_ = process.status.Close()
			_ = process.write.Close()
		}
		return nil, err
	}
	startedBefore := h.m.startMayHaveRun
	h.m.startMayHaveRun = max(h.m.startMayHaveRun, h.generation)
	if err := process.start(); err != nil {
		h.m.startMayHaveRun = startedBefore
		h.m.mu.Unlock()
		closePipes()
		return nil, fmt.Errorf("start the agent program: %w", err)
	}
	h.active.pid, h.active.process, h.active.cmd = process.cmd.Process.Pid, process.cmd.Process, process.cmd
	h.active.status, h.active.output, h.active.waited = process.status, process.output, running.Wait
	if h.m.namespaced && h.m.cfg.MicroVM {
		if h.active.space, err = h.m.holdLocked(h.active.pid); err != nil {
			h.active.unheld = true
			h.m.child = h.active
			h.m.mu.Unlock()
			for _, held := range []any{process.cmd.Stdin, process.cmd.Stdout} {
				if file, ok := held.(*os.File); ok {
					_ = file.Close()
				}
			}
			_, _ = write.Close(), read.Close()
			return nil, err
		}
	}
	h.m.child = h.active
	h.m.mu.Unlock()
	for _, held := range []any{process.cmd.Stdin, process.cmd.Stdout} {
		if file, ok := held.(*os.File); ok {
			_ = file.Close()
		}
	}
	close(h.active.agentSpawned)
	return running, nil
}

func (h *agentHost) refusalLocked(ctx context.Context) error {
	switch {
	case ctx.Err() != nil:
		return errors.New("the launcher's container is stopping; no agent program starts")
	case h.generation <= h.m.lastStop:
		return fmt.Errorf("generation %d was stopped", h.generation)
	}
	return nil
}

// Run runs a command of the role to its end, beside the agent program and in a role-init of its own,
// so it leaves the program's home as it is. Its error carries what the command wrote
// beside Output, with the words that role-init itself writes to the error output.
func (h *agentHost) Run(ctx context.Context, cmd agentrun.Command) error {
	said := &lastLines{}
	var output io.Writer = said
	if cmd.Output != nil {
		output = cmd.Output
	}
	err := h.m.Run(ctx, roleCommand{
		Argv: cmd.Argv, Env: cmd.Environment, Generation: h.generation, Directory: roleCommandStartDir(cmd), Stdout: output, Stderr: said,
	})
	if err == nil {
		return nil
	}
	exit, ended := commandEnded(err)
	err = fmt.Errorf("%w: %s", err, said.text())
	if ended {
		return &agentrun.ExitError{Code: shellCode(exit), Err: err}
	}
	return err
}

func shellCode(exit shimwire.LauncherExit) int {
	for signal := syscall.Signal(1); exit.Signal != "" && signal <= lastSignal; signal++ {
		if signal.String() == exit.Signal {
			return 128 + int(signal)
		}
	}
	return exit.Code
}

func roleCommandStartDir(cmd agentrun.Command) string {
	if shimwire.EnvValue(cmd.Environment, workspace.TaskWorktreeNameVariable) != "" {
		return shimwire.EnvValue(cmd.Environment, "LEGION_WORKSPACE")
	}
	return cmd.Directory
}

const volumeCommandBound = 30 * time.Second

// prepareVolume has the role itself make the directories that its environment names for temporary files and
// caches, and the links to the gh extensions of the image, so a link that a role left on the volume leads
// only where a role can write. Oh My Pi keeps its state in the role's state home only where its directory
// exists there, and else in the home directory, so its role makes that one too.
// A launcher in a tmux pane makes none of them.
func (h *agentHost) prepareVolume(ctx context.Context, program string, env []string) error {
	if h.m.inPane() {
		return nil
	}
	var others []string
	if program == shimwire.AgentProgramOhMyPi {
		state, err := podsafety.StateHome(env)
		if err != nil {
			return err
		}
		if state != "" {
			others = append(others, state)
		}
	}
	argv := podsafety.VolumeCommand(env, cmp.Or(h.m.cfg.ghExtensions, podsafety.GhExtensionsDir), others...)
	if argv == nil {
		return nil
	}
	bound := cmp.Or(h.m.cfg.volumeCommandBound, volumeCommandBound)
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	err := h.Run(bounded, agentrun.Command{Argv: argv, Environment: env})
	if err != nil && ctx.Err() == nil && bounded.Err() != nil {
		err = fmt.Errorf("the role's command, mkdir -p and ln -s, did not end in %s: %w", bound, err)
	}
	if err != nil {
		return fmt.Errorf("make the directories and the gh extensions of the role on the pod's volume: %w", err)
	}
	return nil
}

func (h *agentHost) runIn(directory string) func(ctx context.Context, argv, env []string) error {
	return func(ctx context.Context, argv, env []string) error {
		return h.Run(ctx, agentrun.Command{Argv: argv, Environment: env, Directory: directory})
	}
}

// modelRoute makes the model route of a role on Claude Code, and the environment that belongs to it. The files of
// its settings lie in dir, the private directory of the generation, which the next start clears.
func (h *agentHost) modelRoute(ctx context.Context, settings agentrun.Settings, dir string) (claudelaunch.ModelRouteSettings, []string, error) {
	route, env, err := claudelaunch.PrepareModelRouteOfRole(
		ctx, settings.Environment, onRealRoot(cmp.Or(h.m.cfg.RolesDir, h.m.private), dir), goalHooks(settings), h.runIn(settings.Directory))
	for _, file := range []*string{&route.File, &route.QuietFile} {
		if *file != "" {
			*file = filepath.Join(h.m.roleDir(h.generation, dir), filepath.Base(*file))
		}
	}
	return route, env, err
}

var launcherLife = randomID()

func (h *agentHost) warmCodegraph(ctx context.Context, env []string, dir string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hold, err := h.m.holdRoleCommand(h.generation, cancel)
	if err != nil {
		return
	}
	defer h.m.clearCommandHomes()
	defer h.m.releaseRoleCommand(hold)
	self, err := h.m.cfg.ownExecutable()
	if err == nil {
		err = h.m.Beside(ctx, roleCommand{
			Argv: []string{self, paneHostArgument, shimwire.OpWarmCodegraphPodRun, dir},
			Env:  env, Generation: h.generation, Directory: dir,
		})
	}
	switch {
	case ctx.Err() != nil && !errors.Is(err, errCommandLeft):
		// The end of the build can be seen before the stop that caused it, and err then says only how the build ended.
		forget := h.m.cfg.forgetCodegraphBuild
		if forget == nil {
			forget = workspace.ForgetStoppedCodegraphBuild
		}
		if err := forget(dir, shimwire.EnvValue(env, shimwire.AgentRunEnv)); err != nil {
			h.m.logf("launcher: generation %d of role %s: the stop ended a build of the CodeGraph index of %s, and what it left stays: %v", h.generation, h.m.role, dir, err)
		}
	case err != nil:
		h.m.logf("launcher: generation %d of role %s: the CodeGraph index of %s is not built: %v", h.generation, h.m.role, dir, err)
	}
}

type lastLines struct {
	mu   sync.Mutex
	said []byte
}

const (
	lastLinesKept = 4 * 1024
	lastSignal    = 64
)

func (l *lastLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.said = append(l.said, p...)
	if len(l.said) > lastLinesKept {
		l.said = l.said[len(l.said)-lastLinesKept:]
	}
	return len(p), nil
}

func (l *lastLines) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.said)
}

type agentDaemon struct {
	m          *manager
	generation uint64
	active     *child
	beside     func()
}

func (d *agentDaemon) session() string {
	d.m.mu.Lock()
	defer d.m.mu.Unlock()
	if d.active.agentRun == nil {
		return ""
	}
	return d.active.agentRun.Session
}

// TurnEnded tells the daemon the end of a turn, and returns when the daemon has saved it.
func (d *agentDaemon) TurnEnded(ctx context.Context, end journal.End) error {
	frame, err := turnEndedFrame(end)
	if err != nil {
		return err
	}
	answer, err := d.m.agentCall(ctx, frame.ID, frame)
	if err != nil {
		return err
	}
	said, ok := answer.(shimwire.LauncherTurnEndedAnswer)
	if !ok {
		return fmt.Errorf("the daemon answered %T, want a launcher_turn_ended_answer", answer)
	}
	if said.Error != "" {
		return fmt.Errorf("the daemon saved the end of turn %s not: %s", end.Turn, said.Error)
	}
	return nil
}

func turnEndedFrame(end journal.End) (shimwire.LauncherTurnEnded, error) {
	generation, err := generationOfRun(end.Run)
	if err != nil {
		return shimwire.LauncherTurnEnded{}, fmt.Errorf("the end of turn %s: %w", end.Turn, err)
	}
	if end.Conversation == "" {
		return shimwire.LauncherTurnEnded{}, fmt.Errorf("the end of turn %s names no conversation to send it under", end.Turn)
	}
	return shimwire.LauncherTurnEnded{ID: randomID(), Generation: generation, Session: end.Conversation, End: turnEndOf(end)}, nil
}

func generationOfRun(run string) (uint64, error) {
	spelled := strings.TrimPrefix(run, "g")
	generation, err := strconv.ParseUint(spelled, 10, 64)
	if err != nil || generation == 0 || shimwire.GenerationDir(generation) != run {
		return 0, fmt.Errorf("the run %q is no generation of this launcher", run)
	}
	return generation, nil
}

func taskLaunchOf(launch journal.Launch) claim.TaskLaunch {
	return claim.TaskLaunch{Issue: launch.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Number}
}

func turnEndOf(end journal.End) shimwire.LauncherTurnEnd {
	line := shimwire.LauncherTurnEnd{
		Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At,
		Saved: end.Saved, Model: end.Model, CostUSD: end.CostUSD, Compaction: end.Compaction, Unasked: !end.Work(),
	}
	if call := end.Overdue; call != nil {
		line.Overdue = &shimwire.LauncherOverdueCall{Name: call.Name, Since: call.Since, LimitSeconds: int(call.Limit / time.Second)}
	}
	for _, launch := range end.Launches {
		line.Launches = append(line.Launches, shimwire.LauncherTaskLaunch{TaskLaunch: taskLaunchOf(launch), BindingID: launch.BindingID})
	}
	if end.Silent != nil {
		line.Silent = new(taskLaunchOf(*end.Silent))
	}
	if end.Reason == launcherwire.EndReasonFailed {
		line.Error = &shimwire.LauncherTurnError{
			Code: end.Error.Code, Message: end.Error.Message, Retryable: end.Error.Retryable, RetryAt: end.Error.RetryAt,
		}
		line.NextTry, line.LastTry = end.NextTry, end.LastTry
	}
	return line
}

// Opened takes the orders that the agent follows from now on.
func (d *agentDaemon) Opened(orders agentrun.Orders) {
	d.m.mu.Lock()
	d.active.orders = orders
	d.m.mu.Unlock()
	if d.beside != nil {
		go d.beside()
	}
}

// Changed takes the conversation and the turn of the run. It waits for nothing: the state goes to
// the daemon in a goroutine of its own.
func (d *agentDaemon) Changed(state agentrun.State) {
	d.m.mu.Lock()
	if state.Conversation == "" {
		d.active.agentRun = nil
	} else {
		d.active.agentRun = &shimwire.LauncherAgent{Session: state.Conversation, Conversation: state.Conversation, Turn: state.Turn,
			EndsUnsent: state.EndsUnsent, Compacting: state.Compacting, Unasked: state.Unasked, Stopped: state.Stopped,
			Unsaved: d.active.unsaved}
	}
	d.active.keeper.follow(state.Conversation)
	d.active.agentOpened = true
	d.m.mu.Unlock()
	go func() { _ = d.m.state() }()
}

const (
	unsavedAfter      = time.Minute
	unsavedErrorRunes = 500
)

func (m *manager) conversationMissed(active *child, missed error, now time.Time) {
	m.mu.Lock()
	told := active.unsaved
	switch {
	case missed == nil:
		active.missedSince, active.unsaved = time.Time{}, nil
	case active.missedSince.IsZero():
		active.missedSince = now
	case told == nil && now.Sub(active.missedSince) >= unsavedAfter:
		active.unsaved = &shimwire.LauncherUnsaved{Since: active.missedSince.UTC(), Error: redact.Runes(missed.Error(), unsavedErrorRunes)}
	}
	tells := active.agentRun != nil && active.unsaved != told
	if tells {
		run := *active.agentRun
		run.Unsaved = active.unsaved
		active.agentRun = &run
	}
	m.mu.Unlock()
	if tells {
		go func() { _ = m.state() }()
	}
}

func (m *manager) agentCall(ctx context.Context, id string, frame shimwire.Frame) (shimwire.Frame, error) {
	m.mu.Lock()
	writer, runs, calls := m.writer, m.agentRuns, m.agentCalls
	if writer == nil || calls == nil || calls.ended {
		m.mu.Unlock()
		return nil, errors.New("no daemon connection is up to carry it")
	}
	if !runs {
		m.mu.Unlock()
		return nil, errNoAgentRuns
	}
	answers := make(chan shimwire.Frame, 1)
	calls.waits[id] = answers
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(calls.waits, id)
		m.mu.Unlock()
	}()
	wrote := make(chan error, 1)
	go func() { wrote <- writer.WriteFrameContext(ctx, frame) }()
	select {
	case err := <-wrote:
		if err != nil {
			return nil, fmt.Errorf("%T: %w", frame, err)
		}
	case <-ctx.Done():
		go calls.closeUnlessWritten(wrote)
		return nil, ctx.Err()
	}
	select {
	case answer, open := <-answers:
		if !open {
			return nil, errors.New("the daemon connection ended before it answered")
		}
		return answer, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type agentCalls struct {
	conn  io.Closer
	waits map[string]chan shimwire.Frame
	ended bool
}

func (c *agentCalls) closeUnlessWritten(wrote <-chan error) {
	select {
	case <-wrote:
	case <-time.After(agentEndBound):
		_ = c.conn.Close()
	}
}

func (m *manager) agentAnswer(calls *agentCalls, id string, frame shimwire.Frame) {
	m.mu.Lock()
	answers := calls.waits[id]
	delete(calls.waits, id)
	m.mu.Unlock()
	if answers != nil {
		answers <- frame
	}
}

func (m *manager) agentAnswerFrame(calls *agentCalls) func(shimwire.Frame) bool {
	return func(frame shimwire.Frame) bool {
		switch answer := frame.(type) {
		case shimwire.LauncherTurnEndedAnswer:
			m.agentAnswer(calls, answer.ID, answer)
		default:
			return false
		}
		return true
	}
}

func (m *manager) agentCallsEnded(calls *agentCalls) {
	if calls == nil {
		return
	}
	m.mu.Lock()
	if calls.ended {
		m.mu.Unlock()
		return
	}
	calls.ended = true
	open := calls.waits
	calls.waits = map[string]chan shimwire.Frame{}
	m.mu.Unlock()
	for _, answers := range open {
		close(answers)
	}
}

const envoySessionVariable = "ENVOY_SESSION_ID"

func agentEnvironment(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == envoySessionVariable
	})
}

func (m *manager) clientsSocket() string {
	if m.cfg.RolesDir == "" {
		return ""
	}
	return onRealRoot(m.cfg.RolesDir, filepath.Join(m.cfg.RolesDir, RoleHomesDir, m.role, agentClientsFile))
}

func (m *manager) roleDir(generation uint64, dir string) string {
	if m.namespaced {
		return generationDir(filepath.Join(m.cfg.fixedRoot(), RolePrivateDir), generation)
	}
	return dir
}

// agentSettings gives the run's settings and its program. sessions is the URL by which the launcher itself
// reaches the session database of this generation, or empty where it serves none.
func (m *manager) agentSettings(command shimwire.LauncherStart, env []string, dir, sessions string) (agentrun.Settings, agentrun.Program, error) {
	order := command.Agent
	env = agentEnvironment(env)
	state := shimwire.EnvValue(env, "XDG_STATE_HOME")
	if state == "" {
		return agentrun.Settings{}, nil, errors.New("the start carries no XDG_STATE_HOME, which holds the agent's journal and its conversation")
	}
	if m.cfg.Actor && filepath.Clean(state) != m.stateHome() {
		return agentrun.Settings{}, nil, fmt.Errorf("the start's XDG_STATE_HOME is %s, not %s, the state home of role %s, where the actor's launcher lists the saved reports", state, m.stateHome(), m.role)
	}
	root := cmp.Or(m.cfg.RolesDir, m.private)
	socket := onRealRoot(root, filepath.Join(dir, agentSocketFile))
	roleDir := m.roleDir(command.Generation, dir)
	roleSocket := filepath.Join(roleDir, agentSocketFile)
	roleText, err := launcherPath("the text of the role", order.RoleTextFile, roleDir, dir)
	if err != nil {
		return agentrun.Settings{}, nil, err
	}
	clients := m.clientsSocket()
	for _, path := range []string{socket, roleSocket, clients} {
		if len(path) > 107 {
			return agentrun.Settings{}, nil, fmt.Errorf("the agent's socket %s is longer than the 107 bytes a socket may have", path)
		}
	}
	login, err := m.dispatchLogin()
	if err != nil {
		return agentrun.Settings{}, nil, err
	}
	settings := agentrun.Settings{
		Agent:          agentrun.Agent{Issue: order.Issue, Role: order.Role},
		Run:            shimwire.GenerationDir(command.Generation),
		Conversation:   order.Conversation,
		Directory:      order.Directory,
		Environment:    env,
		SkillInstaller: order.SkillInstaller,
		RoleType:       order.RoleType,
		Goal:           order.Role == string(claim.RoleArchitect),
		NewTries:       order.NewTries,
		CutTurn:        order.CutTurn,
		Limits: agentrun.CallLimits{
			Tool:  time.Duration(order.CallLimits.ToolSeconds) * time.Second,
			Wait:  time.Duration(order.CallLimits.WaitSeconds) * time.Second,
			Model: time.Duration(order.CallLimits.ModelSeconds) * time.Second,
		},
		Socket:    socket,
		Clients:   clients,
		Journal:   filepath.Join(state, agentJournalDir),
		Saved:     filepath.Join(state, agentSavedDir),
		LoginMade: login.Made,
		Log:       m.agentLog(),
		Work:      func(line string) { m.logf("%s", line) },
	}
	kept := []string{settings.Journal, settings.Saved}
	if clients != "" {
		kept = append(kept, filepath.Dir(clients), besideStateOf(settings))
	}
	for _, each := range kept {
		if err := rolefile.MakeDirectories(each, 0o700); err != nil {
			return agentrun.Settings{}, nil, journal.Refusal(fmt.Errorf("make the directory %s: %w", each, err))
		}
	}
	servers := make([]acp.McpServer, 0, len(order.ToolServers))
	for _, server := range order.ToolServers {
		stdio := acp.McpServerStdio{Name: server.Name, Command: server.Command, Args: server.Args}
		for name, value := range server.Env {
			stdio.Env = append(stdio.Env, acp.EnvVariable{Name: name, Value: value})
		}
		servers = append(servers, acp.McpServer{Stdio: &stdio})
	}
	var program agentrun.Program
	switch order.Program {
	case shimwire.AgentProgramClaudeCode:
		program, err = claudecode.Prepare(claudecode.Settings{
			Adapter:     command.Argv,
			Claude:      order.Executable,
			Environment: env,
			Directory:   order.Directory,
			ConfigDir:   agentConfig(command, env),
			Temporary:   roleDir,
			Socket:      roleSocket,
			RoleText:    onRealRoot(root, roleText),
			Model:       order.Model,
			Plugins:     order.PluginDirs,
			ToolServers: servers,
		})
	case shimwire.AgentProgramCodex:
		var gateway codex.Gateway
		if order.ModelGateway != nil {
			gateway = codex.Gateway(*order.ModelGateway)
		}
		program, err = codex.Prepare(codex.Settings{
			Adapter:     command.Argv,
			Codex:       order.Executable,
			Environment: shimwire.WithoutEnv(env, runtime.ClaudeModelKeyCommandFileVariable),
			Directory:   order.Directory,
			Home:        filepath.Join(state, codexHomeDir),
			Socket:      roleSocket,
			RoleText:    order.RoleTextFile,
			Model:       order.Model,
			Effort:      order.Effort,
			Gateway:     gateway,
			ToolServers: servers,
			Hooks:       goalHooks(settings),
		})
	case shimwire.AgentProgramOhMyPi:
		var roleFiles string
		if m.inPane() && order.SkillInstaller != "" {
			roleFiles = filepath.Join(state, paneRoleFilesDir)
		}
		var afterCompaction string
		if settings.Goal {
			afterCompaction = agentrun.GoalCommand
			if err := writeNew(onRealRoot(root, filepath.Join(dir, ompExtensionFile)), ohmypi.Extension); err != nil {
				return agentrun.Settings{}, nil, fmt.Errorf("write the extension of Oh My Pi: %w", err)
			}
		}
		program, err = ohmypi.Prepare(ohmypi.Settings{
			Program:     command.Argv,
			Environment: env,
			Directory:   order.Directory,
			Socket:      roleSocket,
			RoleText:    order.RoleTextFile,
			RoleFiles:   roleFiles,
			Model:       order.Model,
			ToolServers: servers,
			Sessions:    sessions,
			SeesFiles:   m.inPane(),

			AfterCompaction: afterCompaction,
			ExtensionFile:   filepath.Join(roleDir, ompExtensionFile),
		})
	default:
		err = fmt.Errorf("this launcher runs no agent program %q; it runs %q", order.Program, agentPrograms)
	}
	return settings, program, err
}

const ompExtensionFile = "after-compaction.ts"

func goalHooks(settings agentrun.Settings) map[string]any {
	if !settings.Goal {
		return nil
	}
	return agentrun.GoalHooks()
}

func writeNew(path, text string) error {
	file, err := rolefile.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}

// agentConfig is where the agent program keeps its conversations.
func agentConfig(command shimwire.LauncherStart, env []string) string {
	return cmp.Or(shimwire.EnvValue(command.Env, runtime.ClaudeConfigDirVariable),
		filepath.Join(shimwire.EnvValue(env, "XDG_STATE_HOME"), agentConfigDir))
}

func (m *manager) agentLog() *slog.Logger {
	out := m.stderr
	if out == nil {
		out = io.Discard
	}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func launcherPath(what, path, roleDir, dir string) (string, error) {
	if path == "" || roleDir == dir {
		return path, nil
	}
	rest, inside := strings.CutPrefix(path, roleDir+string(filepath.Separator))
	if !inside || !filepath.IsLocal(rest) {
		return "", fmt.Errorf("%s, %s, is not in %s, which is where this role sees the files of its own start", what, path, roleDir)
	}
	return filepath.Join(dir, rest), nil
}

const (
	imageFiles    = "/opt/legion/"
	extensionFlag = "--extension"
)

// withoutMissingPlugins leaves out each extension, plugin directory and tool server whose file under image is not
// there, so the image alone decides which plugins an agent has. It gives the paths that it left out.
func withoutMissingPlugins(command shimwire.LauncherStart, image string) (shimwire.LauncherStart, []string) {
	var missing []string
	lacks := func(path string) bool {
		if !strings.HasPrefix(path, image) {
			return false
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		missing = append(missing, path)
		return true
	}
	argv := make([]string, 0, len(command.Argv))
	for i := 0; i < len(command.Argv); i++ {
		if command.Argv[i] == extensionFlag && i+1 < len(command.Argv) && lacks(command.Argv[i+1]) {
			i++
			continue
		}
		argv = append(argv, command.Argv[i])
	}
	order := *command.Agent
	order.PluginDirs = slices.DeleteFunc(slices.Clone(order.PluginDirs), lacks)
	order.ToolServers = slices.DeleteFunc(slices.Clone(order.ToolServers), func(server shimwire.LauncherToolServer) bool {
		return slices.ContainsFunc(server.Args, lacks)
	})
	command.Argv, command.Agent = argv, &order
	return command, missing
}

func (m *manager) agentFilesOfTheImage(order shimwire.LauncherAgentOrder, argv []string) error {
	named := []struct{ what, path string }{
		{"the skill installer of the role", order.SkillInstaller},
	}
	for i, each := range argv {
		if filepath.IsAbs(each) && (i == 0 || argv[i-1] != extensionFlag) {
			named = append(named, struct{ what, path string }{"the command of the agent program", each})
		}
	}
	for _, command := range order.Beside {
		named = append(named, struct{ what, path string }{"a program beside the agent", command[0]})
	}
	for _, each := range named {
		if each.path == "" {
			continue
		}
		if _, err := os.Stat(each.path); err != nil {
			return fmt.Errorf("%s is not at %s in the image of this pod, which runs sandbox %s as pod %s: %w",
				each.what, each.path, m.cfg.Sandbox, m.cfg.PodUID, err)
		}
	}
	return nil
}

func (m *manager) startAgentRun(ctx context.Context, command shimwire.LauncherStart, env []string, dir string, active *child, mark startMark) error {
	life, endRun := context.WithCancel(ctx)
	m.mu.Lock()
	active.endRun, active.runOrdered = endRun, life.Done()
	if command.Agent.Program == shimwire.AgentProgramOhMyPi {
		active.ends = ompEnds
	}
	m.mu.Unlock()
	go func() {
		select {
		case <-mark.stopped:
			endRun()
		case <-life.Done():
			if ctx.Err() == nil {
				return
			}
		}
		// The answer to a stop and the launcher's own end wait for this start, and a slow disk can hold the
		// start up. What the login or the installer left must not go on for as long.
		m.mu.Lock()
		started, grace := active.process != nil, min(m.cfg.StopGrace, active.ends)
		m.mu.Unlock()
		if started {
			select {
			case <-active.done:
				return
			case <-time.After(grace):
			}
		}
		_ = m.endScope(command.Generation)
	}()
	running := false
	defer func() {
		if !running {
			endRun()
			active.login.Close()
			m.leaveReports(ctx, active)
			close(active.runEnded)
		}
	}()
	host := &agentHost{m: m, generation: command.Generation, active: active}
	if err := host.prepareVolume(life, command.Agent.Program, env); err != nil {
		return err
	}
	warm := shimwire.EnvValue(env, shimwire.WarmCodegraphEnv) == "1"
	if warm {
		env = append(slices.Clip(env), fmt.Sprintf("%s=%s/%s/%d", shimwire.AgentRunEnv, launcherLife, m.role, command.Generation))
	}
	var err error
	own := env
	m.takeReports(active)
	if env, err = active.login.Open(life, env); err != nil {
		return fmt.Errorf("open the agent's login: %w", err)
	}
	active.agentSecrets = active.login.Identity()
	settings, program, err := m.agentSettings(command, env, dir, active.sessions)
	if err != nil {
		return err
	}
	settings.NewWorkspace = active.newWorkspace
	if claude, ok := program.(*claudecode.Claude); ok {
		route, env, err := host.modelRoute(life, settings, dir)
		if err != nil {
			return err
		}
		claude.UseModelRoute(route, env)
	}
	if gateway := command.Agent.ModelGateway; gateway != nil && gateway.CommandFile != "" {
		if err := claudelaunch.CheckModelKeyCommandOfRole(life, gateway.CommandFile, settings.Environment, host.runIn(settings.Directory)); err != nil {
			return err
		}
	}
	daemon := &agentDaemon{m: m, generation: command.Generation, active: active}
	if warm {
		daemon.beside = func() { host.warmCodegraph(life, env, command.Agent.Directory) }
	}
	started := make(chan error, 1)
	running = true
	if program, ok := program.(savesItself); ok {
		go m.followSaves(active, program)
	}
	beside := m.startBeside(life, command, own, settings)
	m.mu.Lock()
	active.beside = beside
	m.mu.Unlock()
	go func() {
		err := m.agentRunner()(life, settings, program, host, daemon, agentDispatch{m})
		if err != nil {
			m.logf("launcher: generation %d of role %s: the run of the agent ended: %v", command.Generation, m.role, err)
		}
		endRun()
		active.login.Close()
		m.mu.Lock()
		if errors.Is(err, agentrun.ErrConversationGone) {
			code := shimwire.LauncherExitConversationUnknown
			active.forcedExit = &code
		}
		m.mu.Unlock()
		m.leaveReports(ctx, active)
		select {
		case <-active.agentSpawned:
			beside.leave(besideLeaves)
		default:
			beside.leave(0)
		}
		close(active.runEnded)
		started <- err
	}()
	select {
	case err := <-started:
		select {
		case <-active.agentSpawned:
			return nil
		default:
		}
		if err == nil {
			err = errors.New("the runner returned before the agent started")
		}
		return err
	case <-active.agentSpawned:
		return nil
	}
}

type reportCount struct {
	unsent, unanswered int
	unknown            string
	late               string // The keys of the reports that the state names as late.
}

func (m *manager) countReports() (count reportCount, late []shimwire.LauncherLateReport) {
	unsent, err := m.unsentReports()
	if err != nil {
		return reportCount{unknown: err.Error()}, nil
	}
	waits, err := m.unsentWaits()
	if err != nil {
		return reportCount{unknown: err.Error()}, nil
	}
	count.unsent = len(unsent)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, wait := range waits {
		if failure, tried := m.reportTries[wait]; !tried || failure != nil && !errors.Is(failure, agentrun.ErrNoLogin) && m.unanswered(wait) {
			count.unanswered++
		}
	}
	for _, report := range unsent {
		if m.unanswered(report.Key) {
			count.unanswered++
		}
		if failure := m.reportTries[report.Key]; failure != nil && time.Since(report.SavedAt) >= reportLateAfter {
			count.late += report.Key + " "
			late = append(late, shimwire.LauncherLateReport{Key: report.Key, Issue: report.Issue, Attempt: report.Attempt,
				Launch: report.Launch, SavedAt: report.SavedAt, Why: failure.Error()})
		}
	}
	return count, late
}

func (m *manager) watchReports(ctx context.Context) {
	for backoff.Sleep(ctx, reportsAgain) == nil {
		m.stateSend.Lock()
		told := m.told
		m.stateSend.Unlock()
		if count, _ := m.countReports(); count != told {
			_ = m.state()
		}
	}
}

type reportSender struct {
	stop  context.CancelFunc
	ended chan struct{}
}

func (m *manager) savedSettings() agentrun.Settings {
	state := m.stateHome()
	return agentrun.Settings{Journal: filepath.Join(state, agentJournalDir), Saved: filepath.Join(state, agentSavedDir), Log: m.agentLog()}
}

func (m *manager) sendReports(ctx context.Context) {
	settings := m.savedSettings()
	if _, err := os.Stat(settings.Saved); errors.Is(err, os.ErrNotExist) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reporting != nil || m.sender != nil || ctx.Err() != nil {
		return
	}
	ctx, stop := context.WithCancel(ctx)
	sender := &reportSender{stop: stop, ended: make(chan struct{})}
	m.sender = sender
	go func() {
		defer close(sender.ended)
		defer stop()
		for failures := 1; ; failures++ {
			login, err := m.dispatchLogin()
			if err == nil {
				settings.LoginMade = login.Made
				err = agentrun.SendSaved(ctx, settings, func(run string) (agentrun.Daemon, error) {
					generation, err := generationOfRun(run)
					return &agentDaemon{m: m, generation: generation}, err
				}, agentDispatch{m})
			}
			if err == nil {
				break
			}
			if backoff.Sleep(ctx, backoff.Wait(reportsAgain, failures)) != nil {
				return
			}
			m.logf("launcher: what the last agent of role %s left is not all sent: %v", m.role, err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.sender == sender {
			m.sender = nil
		}
	}()
}

func (m *manager) takeReports(active *child) {
	m.mu.Lock()
	sender := m.sender
	m.reporting, m.sender = active, nil
	m.mu.Unlock()
	if sender != nil {
		sender.stop()
		<-sender.ended
	}
}

func (m *manager) leaveReports(ctx context.Context, active *child) {
	m.mu.Lock()
	last := m.reporting == active
	if last {
		m.reporting = nil
	}
	m.mu.Unlock()
	if last {
		m.sendReports(ctx)
	}
}

func (m *manager) agentProgramEnded(active *child) (bool, error) {
	if active.runEnded == nil {
		return false, nil
	}
	select {
	case <-active.runEnded:
		return true, nil
	case <-active.runOrdered:
	}
	select {
	case <-active.runEnded:
	case <-time.After(agentEndBound + active.ends):
		m.logf("launcher: generation %d of role %s: the runner had not returned %s after the program ended",
			active.generation, m.role, agentEndBound+active.ends)
	}
	return true, nil
}

var _ io.ReadWriteCloser = (*agentProcess)(nil)
