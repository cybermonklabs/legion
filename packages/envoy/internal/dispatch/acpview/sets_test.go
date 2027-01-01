//go:build testhooks

package acpview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pluginsWithOneSetDown is the plugins' stream of a Dispatch with two sets of NATS servers, the first of them
// down. It cannot say that nobody serves a session: the set that is down was not asked.
func pluginsWithOneSetDown(t *testing.T) agentstream.Source {
	t.Helper()
	sets := agentstreamtest.StartSets(t, dispatchSession)
	sets[0].Stop(t)
	conns := [2]*natsgo.Conn{sets[0].Dispatch(t, sets[0].URL()), sets[1].Dispatch(t, sets[1].URL())}
	agentstreamtest.AwaitConnected(t, conns[1])
	plugins := agentstream.NewPair(clocktest.New(time.Now()), agentstream.NewNATS(conns[0]), agentstream.NewNATS(conns[1]))
	if _, err := plugins.Replay(testwait.Context(t), dispatchSession); err == nil || errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("the plugins' stream answers a replay with %v, want an error that does not say that nobody serves the session", err)
	}
	return plugins
}

// TestAnAgentOverACPOpensWhileOneSetOfServersIsDown: while one of two sets of servers is down, the plugins' stream
// cannot say that no plugin serves a session. The page of an agent that the launcher runs opens all the same, and
// a stop and the question for earlier rows reach the agent.
func TestAnAgentOverACPOpensWhileOneSetOfServersIsDown(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), said("m1", "Hello."))
	plugins := pluginsWithOneSetDown(t)
	newScreen(t).apply(watch(t, newSource(t, l, plugins)).replay().Frames).want("assistant (streaming)\n  text: Hello.")

	// A source without a page that joined the agent asks the plugins' stream first, as a stop from another replica does.
	ctx := testwait.Context(t)
	if answer, err := newSource(t, l, plugins).History(ctx, dispatchSession, contracts.AgentStreamHistoryProbe); err != nil || !strings.Contains(string(answer), `"kind":"history"`) {
		t.Errorf("the question for earlier rows answered %s, %v, want an answer of the agent", answer, err)
	}
	answers := make(chan string, 1)
	go func() {
		answer, err := newSource(t, l, plugins).Interrupt(ctx, ctx, dispatchSession, "t1", ana)
		answers <- fmt.Sprint(string(answer), err)
	}()
	stops := func() []string {
		l.mu.Lock()
		defer l.mu.Unlock()
		return slices.Clone(l.cancels)
	}
	testwait.Eventually(t, "the stop reaches the launcher", func() bool { return len(stops()) != 0 })
	l.say(programSession, turnEnded("t1", "cancelled"))
	if got, want := testwait.Receive(t, "the answer to the stop", answers), `{"outcome":"stopped","v":1,"withdrawn":[]}<nil>`; got != want {
		t.Errorf("the stop of the turn that runs answered %s, want %s", got, want)
	}
	if got := stops(); len(got) != 1 || got[0] != "write "+ana+" stops root t1" {
		t.Errorf("the launcher got %q, want one stop of t1 in %s's name", got, ana)
	}
}

// TestNobodyOverACPWhileOneSetIsDownIsNotCalledNobody: where the dial finds nobody either, the answer is the plugins'
// stream's own error, not the word that nobody serves the session: the set that is down was not asked.
func TestNobodyOverACPWhileOneSetIsDownIsNotCalledNobody(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.gone = true
	plugins := pluginsWithOneSetDown(t)
	source := newSource(t, l, plugins)
	watch(t, source)
	ctx := testwait.Context(t)
	_, view := source.Replay(ctx, dispatchSession)
	_, stop := source.Interrupt(ctx, ctx, dispatchSession, "t1", ana)
	_, earlier := source.History(ctx, dispatchSession, contracts.AgentStreamHistoryProbe)
	for name, err := range map[string]error{"a view": view, "a stop": stop, "earlier rows": earlier} {
		if err == nil || errors.Is(err, agentstream.ErrNoResponder) {
			t.Errorf("%s answered %v, want the error of the plugins' stream", name, err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dials < 3 {
		t.Errorf("the agent was dialled %d times, want once for each of the three requests", l.dials)
	}
}

// countedAgent is the near end of an agent's connection. It counts its own closes, and those of all agents.
type countedAgent struct {
	net.Conn
	own, all *atomic.Int32
}

func (a countedAgent) Close() error {
	a.own.Add(1)
	a.all.Add(1)
	return a.Conn.Close()
}

// TestADialOnEachSetKeepsTheFirstAgentThatAnswers: the relay is dialled on each set of servers at once. The first
// agent that answers is kept without a wait for a set that does not answer, and one that answers later is closed.
// Nobody serves the session only where each set says so.
func TestADialOnEachSetKeepsTheFirstAgentThatAnswers(t *testing.T) {
	t.Parallel()
	closes := new(atomic.Int32)
	serves := func(context.Context, string) (io.ReadWriteCloser, error) {
		near, _ := net.Pipe()
		return countedAgent{near, new(atomic.Int32), closes}, nil
	}
	nobody := func(context.Context, string) (io.ReadWriteCloser, error) {
		return nil, fmt.Errorf("a set: %w", acprelay.ErrNobody)
	}
	down := errors.New("no server of the set answers")
	away := func(context.Context, string) (io.ReadWriteCloser, error) { return nil, down }
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	stalls := func(context.Context, string) (io.ReadWriteCloser, error) {
		<-held
		return nil, down
	}
	ctx := testwait.Context(t)

	for name, dial := range map[string]Dial{
		"on the second set":                          OnEachSet(nobody, serves),
		"on the first set, while the second is down": OnEachSet(serves, away),
		"on the one set":                             OnEachSet(serves),
	} {
		agent, err := dial(ctx, dispatchSession)
		if err != nil {
			t.Errorf("the agent %s: the dial answered %v, want the agent", name, err)
			continue
		}
		_ = agent.Close()
	}
	answered := make(chan error, 1)
	go func() {
		agent, err := OnEachSet(stalls, serves)(ctx, dispatchSession)
		if err == nil {
			err = agent.Close()
		}
		answered <- err
	}()
	if err, ok := testwait.Within(answered, 10*time.Second); !ok {
		t.Errorf("the dial waits for the set that does not answer")
	} else if err != nil {
		t.Errorf("the agent on a set, while the other does not answer: the dial answered %v, want the agent", err)
	}
	if _, err := OnEachSet(nobody, nobody)(ctx, dispatchSession); !errors.Is(err, acprelay.ErrNobody) {
		t.Errorf("nobody on either set: the dial answered %v, want %v", err, acprelay.ErrNobody)
	}
	if _, err := OnEachSet(nobody, away)(ctx, dispatchSession); !errors.Is(err, down) || errors.Is(err, acprelay.ErrNobody) {
		t.Errorf("nobody on one set, the other down: the dial answered %v, want %v", err, down)
	}

	closes.Store(0)
	agent, err := OnEachSet(serves, serves)(ctx, dispatchSession)
	if err != nil {
		t.Fatalf("an agent on each set: the dial answered %v, want an agent", err)
	}
	testwait.Eventually(t, "the agent that answered later is closed", func() bool { return closes.Load() == 1 })
	if kept, ok := agent.(countedAgent); !ok || kept.own.Load() != 0 {
		t.Errorf("the dial gave %T, or closed the agent that it kept", agent)
	}
	_ = agent.Close()
}

// TestASetThatIsDownIsNotDialled: where the plugins' stream does not reach a set, the dial on that set answers
// nats.ErrDisconnected at once and is not made, so a dial on each set that no agent answers does not wait for
// the set that is down.
func TestASetThatIsDownIsNotDialled(t *testing.T) {
	t.Parallel()
	dialled := new(atomic.Int32)
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	stalls := func(context.Context, string) (io.ReadWriteCloser, error) {
		dialled.Add(1)
		<-held
		return nil, errors.New("no server of the set answers")
	}
	nobody := func(context.Context, string) (io.ReadWriteCloser, error) {
		return nil, fmt.Errorf("a set: %w", acprelay.ErrNobody)
	}
	serves := func(context.Context, string) (io.ReadWriteCloser, error) {
		dialled.Add(1)
		near, _ := net.Pipe()
		return near, nil
	}
	down, up := func() bool { return false }, func() bool { return true }
	ctx := testwait.Context(t)

	answered := make(chan error, 1)
	go func() {
		_, err := OnEachSet(nobody, WhileUp(down, stalls))(ctx, dispatchSession)
		answered <- err
	}()
	if err, ok := testwait.Within(answered, 10*time.Second); !ok {
		t.Errorf("nobody on one set, the other down: the dial waits for the set that is down")
	} else if !errors.Is(err, natsgo.ErrDisconnected) || errors.Is(err, acprelay.ErrNobody) {
		t.Errorf("nobody on one set, the other down: the dial answered %v, want %v", err, natsgo.ErrDisconnected)
	}
	if n := dialled.Load(); n != 0 {
		t.Errorf("the set that is down was dialled %d times, want none", n)
	}
	agent, err := WhileUp(up, serves)(ctx, dispatchSession)
	if err != nil {
		t.Fatalf("a set that is up: the dial answered %v, want the agent", err)
	}
	_ = agent.Close()
	if n := dialled.Load(); n != 1 {
		t.Errorf("the set that is up was dialled %d times, want once", n)
	}
}

// TestADialOnEachSetEndsWithItsCaller: a dial on each set answers when its caller stops waiting, also where the
// dial on a set does not end with the caller's context, and it closes an agent that answers after that.
func TestADialOnEachSetEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	held, late := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(held) })
	stalls := func(context.Context, string) (io.ReadWriteCloser, error) {
		<-held
		return nil, errors.New("no server of the set answers")
	}
	closes := new(atomic.Int32)
	servesLate := func(context.Context, string) (io.ReadWriteCloser, error) {
		<-late
		near, _ := net.Pipe()
		return countedAgent{near, new(atomic.Int32), closes}, nil
	}
	ctx, stop := context.WithCancel(testwait.Context(t))
	answered := make(chan error, 1)
	go func() {
		_, err := OnEachSet(stalls, servesLate)(ctx, dispatchSession)
		answered <- err
	}()
	stop()
	if err, ok := testwait.Within(answered, 10*time.Second); !ok {
		t.Fatal("the dial waits for its sets after its caller stopped waiting")
	} else if !errors.Is(err, context.Canceled) {
		t.Errorf("the dial answered %v after its caller stopped waiting, want %v", err, context.Canceled)
	}
	close(late)
	testwait.Eventually(t, "the agent that answered after the caller stopped waiting is closed", func() bool { return closes.Load() == 1 })
}
