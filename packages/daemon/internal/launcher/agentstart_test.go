package launcher

import (
	"context"
	"errors"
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
	go func() { answered <- m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}) }()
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
