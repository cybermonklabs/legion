//go:build testhooks

package acpview

import (
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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
	if answer, err := newSource(t, l, plugins).Interrupt(ctx, ctx, dispatchSession, "t0", ana); err != nil || !strings.Contains(string(answer), string(agentstream.NothingToStop)) {
		t.Errorf("the stop of a turn that has ended answered %s, %v, want %s from the agent", answer, err, agentstream.NothingToStop)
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
