package launcher

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// agentPrograms are the programs that this launcher runs itself, over the Agent Client Protocol. The
// daemon reads them in the hello and orders only one of them.
var agentPrograms = []string{shimwire.AgentProgramClaudeCode}

// agentRunner is the runner of one run: agentrun.Run, or what the manager's own field names, which
// is how a test puts a stand-in in its place without touching the runs of every other test.
func (m *manager) agentRunner() func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon) error {
	if m.runAgent != nil {
		return m.runAgent
	}
	return agentrun.Run
}

const (
	agentSocketFile = "agent.sock"
	agentJournalDir = "agent/journal"
	agentSavedDir   = "agent/saved"
	agentConfigDir  = "claude"
)

// agentEndBound is how long the launcher waits, after an order to end the run, for the runner to send
// its last ends and to return. The runner itself keeps to ten seconds. A run whose program ended by
// itself has no such limit: its runner returns when each saved report has its final answer.
const agentEndBound = 15 * time.Second

const agentWriteGrace = time.Second

var errNoAgentRuns = errors.New("the daemon of this connection does not take the lines of an agent run")

// agentProcess is one run of the agent program for the runner: its input and its output are the
// pipes of the role's process, and End kills every process the role has.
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

// End ends every process of the role, also one that outlived the program, as a stop does. It returns
// nil only when nothing of the role is left. In a microVM the launcher holds the role's user
// namespace and sweeps it; outside one role-init is the init of a PID namespace of its own, so its
// end ends the role with it; with no namespaces at all the role is a process group of its own.
func (p *agentProcess) End(ctx context.Context) error {
	active := p.active
	if active.process == nil {
		return errors.New("the agent program has no process, so nothing of it was ended")
	}
	_ = active.process.Signal(os.Interrupt)
	if p.m.namespaced && p.m.cfg.MicroVM {
		return active.sweep()
	}
	// A killed process answers a signal until somebody waits for it, so the launcher's own wait runs
	// here too; Wait serves the runner and the launcher once.
	go func() { _ = p.Wait() }()
	if p.m.namespaced {
		_ = active.process.Kill()
		return goneWithin(ctx, active.pid, fmt.Sprintf("role-init %d of the agent program", active.pid))
	}
	_ = syscall.Kill(-active.pid, syscall.SIGKILL)
	return goneWithin(ctx, -active.pid, fmt.Sprintf("the process group %d of the agent program", active.pid))
}

// goneWithin waits until nothing answers at target, a process or, when it is negative, a process
// group. It says what is left when the context ends first.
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

// agentHost starts the processes of a run as the role, in the way a generation's child starts today.
type agentHost struct {
	m          *manager
	generation uint64
	active     *child
}

func (h *agentHost) start(cmd agentrun.Command) (*roleProcess, *os.File, *os.File, error) {
	process, err := h.m.command(shimwire.LauncherStart{Generation: h.generation, Argv: cmd.Argv}, cmd.Environment)
	if err != nil {
		return nil, nil, nil, err
	}
	process.cmd.Dir = cmd.Directory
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
	if err := process.start(); err != nil {
		h.m.mu.Unlock()
		closePipes()
		return nil, fmt.Errorf("start the agent program: %w", err)
	}
	h.active.pid, h.active.process, h.active.cmd = process.cmd.Process.Pid, process.cmd.Process, process.cmd
	h.active.status, h.active.output, h.active.waited = process.status, process.output, running.Wait
	if h.m.namespaced && h.m.cfg.MicroVM {
		user, err := holdRoleNamespace(h.active.pid)
		if err != nil {
			h.active.unheld = true
			_ = h.active.process.Signal(syscall.SIGSTOP)
			swept := h.active.sweep()
			if swept == nil {
				h.active.release()
				_ = running.Wait()
				_ = process.status.Close()
				flushRoleOutput(process.output)
			}
			h.m.mu.Unlock()
			for _, held := range []any{process.cmd.Stdin, process.cmd.Stdout} {
				if file, ok := held.(*os.File); ok {
					_ = file.Close()
				}
			}
			_, _ = write.Close(), read.Close()
			return nil, errors.Join(fmt.Errorf("hold role-init's user namespace, which the launcher ends the role's processes by: %w", err), swept)
		}
		h.active.user = user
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

// refusalLocked says why this run may not start now. The manager's lock is held.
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
// so it leaves the program's home as it is. Its error carries what the command wrote.
func (h *agentHost) Run(ctx context.Context, cmd agentrun.Command) error {
	said := &lastLines{}
	if err := h.m.Run(ctx, roleCommand{
		Argv: cmd.Argv, Env: cmd.Environment, Generation: h.generation, Directory: cmd.Directory, Stdout: said, Stderr: said,
	}); err != nil {
		return fmt.Errorf("%w: %s", err, said.text())
	}
	return nil
}

// lastLines keeps the end of what a command wrote, for the error of a command that failed.
type lastLines struct {
	mu   sync.Mutex
	said []byte
}

const lastLinesKept = 4 * 1024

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

// agentDaemon is the daemon of a run, as the runner sees it. Each call goes over the connection that
// is up now, and is answered in the goroutine that reads it.
type agentDaemon struct {
	m          *manager
	generation uint64
	active     *child
}

func (d *agentDaemon) session() string {
	d.m.mu.Lock()
	defer d.m.mu.Unlock()
	if d.active.agentRun == nil {
		return ""
	}
	return d.active.agentRun.Session
}

// StartTask asks the daemon whether the agent may start its task.
func (d *agentDaemon) StartTask(ctx context.Context) (agentrun.StartAnswer, error) {
	frame := shimwire.LauncherStartTask{ID: randomID(), Generation: d.generation, Session: d.session()}
	answer, err := d.m.agentCall(ctx, frame.ID, frame)
	if err != nil {
		return agentrun.StartAnswer{}, err
	}
	said, ok := answer.(shimwire.LauncherStartTaskAnswer)
	if !ok {
		return agentrun.StartAnswer{}, fmt.Errorf("the daemon answered %T, want a launcher_start_task_answer", answer)
	}
	if err := said.Validate(); err != nil {
		return agentrun.StartAnswer{}, err
	}
	switch said.State {
	case shimwire.StartTaskMayStart:
		return agentrun.StartAnswer{Launch: journal.Launch{
			Issue: said.Launch.Issue, Task: said.Launch.Task, Attempt: said.Launch.Attempt,
			Number: said.Launch.Launch, BindingID: said.Launch.BindingID,
		}}, nil
	case shimwire.StartTaskWait:
		return agentrun.StartAnswer{Wait: said.Reason}, nil
	default:
		return agentrun.StartAnswer{}, nil
	}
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

// turnEndedFrame makes the line of one saved end. The session and the generation are those in which
// the turn ran, which the end itself names: an end that was saved before a restart, or before the
// program lost its conversation, goes out under its own run and its own conversation, not under the
// one that sends it. An end whose run or conversation cannot be read is refused by name.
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

// generationOfRun reads the generation out of the key of a run, which the launcher writes with
// shimwire.GenerationDir when it starts one.
func generationOfRun(run string) (uint64, error) {
	spelled := strings.TrimPrefix(run, "g")
	generation, err := strconv.ParseUint(spelled, 10, 64)
	if err != nil || generation == 0 || shimwire.GenerationDir(generation) != run {
		return 0, fmt.Errorf("the run %q is no generation of this launcher", run)
	}
	return generation, nil
}

// turnEndOf is the wire form of a saved end. The journal's own error and next try belong only to a
// turn that failed, and the journal drops both when a stop makes the reason stopped.
func turnEndOf(end journal.End) shimwire.LauncherTurnEnd {
	line := shimwire.LauncherTurnEnd{
		Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At,
		Saved: end.Saved, Model: end.Model, CostUSD: end.CostUSD,
	}
	if end.Launch != (journal.Launch{}) {
		line.Launch = &shimwire.LauncherTaskLaunch{BindingID: end.Launch.BindingID}
		line.Launch.Issue, line.Launch.Task = end.Launch.Issue, end.Launch.Task
		line.Launch.Attempt, line.Launch.Launch = end.Launch.Attempt, end.Launch.Number
	}
	if end.Reason == launcherwire.EndReasonFailed {
		line.Error = &shimwire.LauncherTurnError{
			Code: end.Error.Code, Message: end.Error.Message, Retryable: end.Error.Retryable, RetryAt: end.Error.RetryAt,
		}
		line.NextTry = end.NextTry
	}
	return line
}

// SendReport gives the daemon a report that the agent saved, and returns the final answer to it.
func (d *agentDaemon) SendReport(ctx context.Context, report json.RawMessage) (int, string, error) {
	frame := shimwire.LauncherSavedReport{ID: randomID(), Generation: d.generation, Request: report}
	answer, err := d.m.agentCall(ctx, frame.ID, frame)
	if err != nil {
		return 0, "", err
	}
	said, ok := answer.(shimwire.LauncherSavedReportAnswer)
	if !ok {
		return 0, "", fmt.Errorf("the daemon answered %T, want a launcher_saved_report_answer", answer)
	}
	if err := said.Validate(); err != nil {
		return 0, "", err
	}
	if said.Error != "" {
		return 0, "", fmt.Errorf("the saved report has no final answer: %s", said.Error)
	}
	return said.Status, said.Body, nil
}

// errWaitNotTaken is the error of a daemon that takes no declared wait. It is the runner's own, so
// the runner keeps the wait and lets the ends of turns go on; any other error holds them back.
var errWaitNotTaken = agentrun.ErrWaitNotTaken

// DeclareWait takes no wait in the first version.
func (d *agentDaemon) DeclareWait(context.Context, launcherwire.SavedWait) (int, string, error) {
	d.m.mu.Lock()
	takes := d.m.declaredWaits
	d.m.mu.Unlock()
	if !takes {
		return 0, "", errWaitNotTaken
	}
	return 0, "", errors.New("this launcher has no line for a declared wait yet")
}

// Changed takes the conversation and the turn of the run. It waits for nothing: the state goes to
// the daemon in a goroutine of its own.
func (d *agentDaemon) Changed(state agentrun.State) {
	d.m.mu.Lock()
	if state.Conversation == "" {
		d.active.agentRun = nil
	} else {
		d.active.agentRun = &shimwire.LauncherAgent{Session: state.Conversation, Conversation: state.Conversation, Turn: state.Turn}
	}
	d.active.keeper.follow(state.Conversation)
	first := !d.active.agentOpened
	d.active.agentOpened = true
	d.m.mu.Unlock()
	if first {
		close(d.active.agentStarted)
	}
	go func() { _ = d.m.state() }()
}

// agentCall sends one request of the runner and waits for its answer. The answer comes from the
// goroutine that reads the connection, so a start or a stop never holds it up. When the connection
// ends, the call fails and the runner makes it again on the next one.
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

// agentCalls are the calls of the runner that one daemon connection carries. A call belongs to the
// connection it was written on: an answer of a connection that has ended reaches nobody, and a call
// made after that connection's reader ended is refused rather than left waiting for an answer that
// cannot come.
type agentCalls struct {
	conn  io.Closer
	waits map[string]chan shimwire.Frame
	ended bool
}

func (c *agentCalls) closeUnlessWritten(wrote <-chan error) {
	select {
	case <-wrote:
	case <-time.After(agentWriteGrace):
		_ = c.conn.Close()
	}
}

// agentAnswer hands an answer to the call that waits for it. It is called in the goroutine that
// reads the connection and returns at once.
func (m *manager) agentAnswer(calls *agentCalls, id string, frame shimwire.Frame) {
	m.mu.Lock()
	answers := calls.waits[id]
	delete(calls.waits, id)
	m.mu.Unlock()
	if answers != nil {
		answers <- frame
	}
}

// agentAnswerFrame takes the answers of the daemon out of the launcher's commands. The goroutine
// that reads the connection hands each one over itself, so a start or a stop that holds the command
// loop never holds up a runner waiting for one. Each answer goes only to a call of the connection
// that carried it.
func (m *manager) agentAnswerFrame(calls *agentCalls) func(shimwire.Frame) bool {
	return func(frame shimwire.Frame) bool {
		switch answer := frame.(type) {
		case shimwire.LauncherStartTaskAnswer:
			m.agentAnswer(calls, answer.ID, answer)
		case shimwire.LauncherTurnEndedAnswer:
			m.agentAnswer(calls, answer.ID, answer)
		case shimwire.LauncherSavedReportAnswer:
			m.agentAnswer(calls, answer.ID, answer)
		default:
			return false
		}
		return true
	}
}

// agentCallsEnded fails every open call of the runner, because the connection that carries them has
// ended.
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

// envoySessionVariable names the session a program of the old way reports under. The runtime knows
// it (internal/runtime/paneenv.go), so it can reach a start of its own one day.
const envoySessionVariable = "ENVOY_SESSION_ID"

// agentEnvironment is the environment of the program of a run. The session of an agent of the new
// way is the ID of its ACP conversation, and nothing else: Claude Code's plugin reads
// ENVOY_SESSION_ID before the ID of the conversation, so a program whose environment carried one
// would register under one name and report its turns under another, and its start of a task would
// be answered "none" for ever. The launcher sets none and takes one it is given out.
func agentEnvironment(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == envoySessionVariable
	})
}

// agentSettings are the settings of one run: the paths that the role and the launcher both see, and
// what the order says. The state directory, and Claude Code's directory in it, is one path for both:
// the issue's volume is mounted at the same place in the launcher's container and in the role's
// namespaces, so only the private directory of a generation has two views, which launcherPath
// translates.
func (m *manager) agentSettings(command shimwire.LauncherStart, env []string, dir string) (agentrun.Settings, claudecode.Settings, error) {
	order := command.Agent
	env = agentEnvironment(env)
	state := shimwire.EnvValue(env, "XDG_STATE_HOME")
	if state == "" {
		return agentrun.Settings{}, claudecode.Settings{}, errors.New("the start carries no XDG_STATE_HOME, which holds the agent's journal and its conversation")
	}
	socket := filepath.Join(dir, agentSocketFile)
	roleDir := dir
	if m.namespaced {
		roleDir = generationDir(filepath.Join(m.cfg.fixedRoot(), RolePrivateDir), command.Generation)
	}
	roleSocket := filepath.Join(roleDir, agentSocketFile)
	roleText, err := launcherPath("the text of the role", order.RoleTextFile, roleDir, dir)
	if err != nil {
		return agentrun.Settings{}, claudecode.Settings{}, err
	}
	for _, path := range []string{socket, roleSocket} {
		if len(path) > 107 {
			return agentrun.Settings{}, claudecode.Settings{}, fmt.Errorf("the agent's socket %s is longer than the 107 bytes a socket may have", path)
		}
	}
	settings := agentrun.Settings{
		Agent:          agentrun.Agent{Issue: order.Issue, Role: order.Role},
		Run:            shimwire.GenerationDir(command.Generation),
		Conversation:   order.Conversation,
		Directory:      order.Directory,
		Environment:    env,
		SkillInstaller: order.SkillInstaller,
		RoleType:       order.RoleType,
		NewTries:       order.NewTries,
		Socket:         socket,
		Journal:        filepath.Join(state, agentJournalDir),
		Saved:          filepath.Join(state, agentSavedDir),
		Log:            m.agentLog(),
	}
	for _, each := range []string{settings.Journal, settings.Saved} {
		if err := os.MkdirAll(each, 0o700); err != nil {
			return agentrun.Settings{}, claudecode.Settings{}, err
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
	claude := claudecode.Settings{
		Adapter:     command.Argv,
		Claude:      order.Executable,
		Environment: env,
		Directory:   order.Directory,
		ConfigDir:   filepath.Join(state, agentConfigDir),
		Temporary:   roleDir,
		Socket:      roleSocket,
		RoleText:    roleText,
		Model:       order.Model,
		Plugins:     order.PluginDirs,
		ToolServers: servers,
	}
	return settings, claude, nil
}

// agentLog is the logger of the runner of a run. It writes the role's log, which is the launcher's
// own error output, and leaves out what the runner says at the debug level, because a line of the
// agent's work belongs to nobody but the agent.
func (m *manager) agentLog() *slog.Logger {
	out := m.stderr
	if out == nil {
		out = io.Discard
	}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

// launcherPath gives the launcher's own view of a path that the order names as the role sees it.
// The daemon writes the files of a start into the role's own private directory of the generation,
// which the role sees at the fixed root and the launcher in the role's slot. A path that is not in
// that directory, such as the one of another role, is refused by name: the launcher reads the files
// of this role and of no other.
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

// agentFilesOfTheImage reads that each file of a run is in this pod's image before the run begins:
// every absolute path that is a word of the program's command, and the skill installer. A relative
// name is for the role's PATH, and Claude Code is not read, because the start script installs it.
// The launcher knows no name of its image, so the error names the file, the sandbox and the pod.
func (m *manager) agentFilesOfTheImage(order shimwire.LauncherAgentOrder, argv []string) error {
	named := []struct{ what, path string }{
		{"the skill installer of the role", order.SkillInstaller},
	}
	for _, each := range argv {
		if filepath.IsAbs(each) {
			named = append(named, struct{ what, path string }{"the command of the agent program", each})
		}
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

// startAgentRun starts a run of the new way. The runner starts the program through the host, so the
// child of the generation is the program's process.
func (m *manager) startAgentRun(ctx context.Context, command shimwire.LauncherStart, env []string, dir string, active *child, mark startMark) error {
	if command.Agent.Program != shimwire.AgentProgramClaudeCode {
		return fmt.Errorf("this launcher runs no agent program %q; it runs %q", command.Agent.Program, agentPrograms)
	}
	settings, claude, err := m.agentSettings(command, env, dir)
	if err != nil {
		return err
	}
	program, err := claudecode.Prepare(claude)
	if err != nil {
		return err
	}
	life, endRun := context.WithCancel(ctx)
	m.mu.Lock()
	active.endRun, active.runOrdered = endRun, life.Done()
	m.mu.Unlock()
	go func() {
		select {
		case <-mark.stopped:
			endRun()
		case <-active.runEnded:
		}
	}()
	host := &agentHost{m: m, generation: command.Generation, active: active}
	daemon := &agentDaemon{m: m, generation: command.Generation, active: active}
	started := make(chan error, 1)
	go func() {
		err := m.agentRunner()(life, settings, program, host, daemon)
		m.mu.Lock()
		if errors.Is(err, agentrun.ErrConversationGone) {
			code := shimwire.LauncherExitConversationUnknown
			active.forcedExit = &code
		}
		m.mu.Unlock()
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

// agentProgramEnded says that the program of a run has ended, and gives what its wait returned.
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
	case <-time.After(agentEndBound):
		m.logf("launcher: generation %d of role %s: the runner had not returned %s after the program ended",
			active.generation, m.role, agentEndBound)
	}
	return true, nil
}

var _ io.ReadWriteCloser = (*agentProcess)(nil)
