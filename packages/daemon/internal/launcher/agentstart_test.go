package launcher

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func agentOrder(t *testing.T) (*manager, shimwire.LauncherStart, []string, string, *child) {
	t.Helper()
	m := agentManager(t)
	dir := generationDir(m.private, 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	text := filepath.Join(dir, "role.md")
	if err := os.WriteFile(text, []byte("role"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"/bin/true"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "a", RoleType: "implementer",
			Directory: state, RoleTextFile: text, SkillInstaller: "/bin/true"}}
	active := &child{generation: 7, dir: dir, agentStarted: make(chan struct{}), agentSpawned: make(chan struct{}),
		runEnded: make(chan struct{}), done: make(chan struct{}), unproven: make(chan struct{})}
	return m, command, append(os.Environ(), "XDG_STATE_HOME="+state), dir, active
}

func heldRunner(m *manager, run func(context.Context, agentrun.Host, agentrun.Daemon) error) {
	m.runAgent = func(ctx context.Context, _ agentrun.Settings, _ agentrun.Program, host agentrun.Host, daemon agentrun.Daemon) error {
		return run(ctx, host, daemon)
	}
}

func TestAStartIsAnsweredWhenTheAgentProgramRunsAndNotWhenItsConversationOpens(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	spawned, release := make(chan struct{}), make(chan struct{})
	heldRunner(m, func(ctx context.Context, host agentrun.Host, daemon agentrun.Daemon) error {
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
		if err != nil {
			return err
		}
		defer func() {
			end, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			_, _ = process.End(end), process.Close()
		}()
		close(spawned)
		<-release
		daemon.Changed(agentrun.State{Conversation: "opened"})
		<-ctx.Done()
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		answered <- m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})})
	}()
	<-spawned
	select {
	case err := <-answered:
		if err != nil {
			t.Errorf("the start of a run whose program runs: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the program's process runs, and the start still waits for the conversation to open")
	}
	close(release)
	cancel()
	<-active.runEnded
}

func TestAStopThatComesWhileTheConversationOpensEndsTheRun(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	opening := make(chan context.Context, 1)
	heldRunner(m, func(ctx context.Context, host agentrun.Host, _ agentrun.Daemon) error {
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
		if err != nil {
			return err
		}
		defer func() {
			end, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			_, _ = process.End(end), process.Close()
		}()
		opening <- ctx
		<-ctx.Done()
		return nil
	})
	mark := startMark{stopped: make(chan struct{})}
	answered := make(chan error, 1)
	go func() { answered <- m.startAgentRun(context.Background(), command, env, dir, active, mark) }()
	life := <-opening
	close(mark.stopped)
	select {
	case <-life.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a stop came while the conversation was opening, and the run went on")
	}
	<-answered
	<-active.runEnded
}

func TestACallOfTheRunnerLeavesWhenItsCallerSays(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	m.writer, m.agentRuns = shimwire.NewWriter(sender), true
	m.agentCalls = &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := m.agentCall(ctx, "a-call-nobody-reads", shimwire.LauncherStartTask{ID: "a-call-nobody-reads", Generation: 7, Session: "ses-1"})
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the call left with %v, want its caller's deadline", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the call of the runner holds its caller while nobody reads the daemon's connection")
	}
	// The call left, and the half-written frame still holds the shared writer. Everything else the
	// launcher says goes through that writer, so the connection must be closed: here the launcher's
	// own state reaches its end rather than waiting behind the frame nobody read.
	wrote := make(chan error, 1)
	go func() { wrote <- m.state() }()
	select {
	case err := <-wrote:
		if err == nil {
			t.Error("the launcher's state was written while a call's frame still held the writer")
		}
	case <-time.After(10 * time.Second):
		t.Error("the launcher's state waits behind the frame of a call whose caller has left: the shared writer was never released")
	}
}

// TestACallMadeAfterTheReaderEndedIsRefused covers the order F5 leaves open once the reader's end no
// longer waits for the command loop: the reader of a connection has ended, serve has not yet reached
// its cleanup because a start holds it, and the runner makes a new call. Nothing can answer it, so
// it must be refused at once rather than wait for an answer that cannot come.
func TestACallMadeAfterTheReaderEndedIsRefused(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	calls := &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(sender), true, calls
	m.agentCallsEnded(calls)
	refused := make(chan error, 1)
	go func() {
		_, err := m.agentCall(context.Background(), "a-call-after-the-reader",
			shimwire.LauncherStartTask{ID: "a-call-after-the-reader", Generation: 7, Session: "ses-1"})
		refused <- err
	}()
	select {
	case err := <-refused:
		if err == nil {
			t.Error("a call made after the connection's reader ended was taken, and nothing can answer it")
		}
	case <-time.After(10 * time.Second):
		t.Error("a call made after the connection's reader ended waits for an answer that cannot come")
	}
}

// TestAnAnswerOfAnEndedConnectionReachesNoCallOfTheNextOne covers the second half of F5: the reader
// of the old connection hands over a late answer while the next connection already carries a call of
// the same ID. The old answer belongs to a call that has ended, so it must not close or answer the
// call of the connection that is up now.
func TestAnAnswerOfAnEndedConnectionReachesNoCallOfTheNextOne(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	sender, receiver := net.Pipe()
	defer func() { _, _ = sender.Close(), receiver.Close() }()
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(io.Discard, receiver)
	}()
	earlier := &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(sender), true, earlier
	m.agentCallsEnded(earlier)
	now := &agentCalls{conn: sender, waits: map[string]chan shimwire.Frame{}}
	m.mu.Lock()
	m.agentCalls = now
	m.mu.Unlock()
	const id = "a-call-of-both-connections"
	answered := make(chan shimwire.Frame, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		answer, err := m.agentCall(ctx, id, shimwire.LauncherStartTask{ID: id, Generation: 8, Session: "ses-2"})
		if err != nil {
			t.Errorf("the call of the connection that is up: %v", err)
		}
		answered <- answer
	}()
	for waited := 0; ; waited++ {
		m.mu.Lock()
		open := len(now.waits)
		m.mu.Unlock()
		if open == 1 {
			break
		}
		if waited > 2000 {
			t.Fatal("the call of the connection that is up never waited for an answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.agentAnswerFrame(earlier)(shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait, Reason: "the answer of the connection that ended"})
	select {
	case answer := <-answered:
		t.Fatalf("the call of the connection that is up was answered with %#v, which came over the connection that had ended", answer)
	case <-time.After(200 * time.Millisecond):
	}
	m.agentAnswerFrame(now)(shimwire.LauncherStartTaskAnswer{ID: id, State: shimwire.StartTaskWait, Reason: "the answer of this connection"})
	select {
	case answer := <-answered:
		said, ok := answer.(shimwire.LauncherStartTaskAnswer)
		if !ok || said.Reason != "the answer of this connection" {
			t.Fatalf("the call was answered with %#v, want the answer of the connection that is up", answer)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the answer of the connection that is up never reached its call")
	}
	_ = sender.Close()
	<-read
}

func TestTheEndOfTheConnectionEndsEveryCallOfTheRunner(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	m.acknowledged = make(chan struct{})
	fromLauncher, toLauncher := net.Pipe()
	defer func() { _, _ = fromLauncher.Close(), toLauncher.Close() }()
	held, release := make(chan struct{}), make(chan struct{})
	m.childStarting = func(startMark) { close(held); <-release }
	served := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, err := m.serve(ctx, "test", func(context.Context, string) (net.Conn, error) { return toLauncher, nil })
		served <- err
	}()
	reader, writer := shimwire.NewReader(fromLauncher), shimwire.NewWriter(fromLauncher)
	if _, err := readFrame(reader); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{AgentRuns: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := readFrame(reader); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/true"}}); err != nil {
		t.Fatal(err)
	}
	<-held
	answered := make(chan error, 1)
	go func() {
		_, err := m.agentCall(context.Background(), "a-call-of-the-runner",
			shimwire.LauncherStartTask{ID: "a-call-of-the-runner", Generation: 1, Session: "ses-1"})
		answered <- err
	}()
	if _, err := readFrame(reader); err != nil {
		t.Fatal(err)
	}
	_ = fromLauncher.Close()
	select {
	case <-answered:
	case <-time.After(10 * time.Second):
		t.Error("the daemon's connection ended, and the call of the runner waits for the start that holds the command loop")
	}
	close(release)
	cancel()
	<-served
}
