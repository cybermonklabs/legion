package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type stateAsks struct {
	*fake.Conn
	asks atomic.Int64
}

func (c *stateAsks) GetState(ctx context.Context) (runtime.ConnState, error) {
	c.asks.Add(1)
	return c.Conn.GetState(ctx)
}

// TestARestoredWorkingClaimIsNotAskedWhetherItsTurnRuns: the shim numbers its turn ends and says
// so in its hello, so the turn's end comes on its stream and the daemon never asks.
func TestARestoredWorkingClaimIsNotAskedWhetherItsTurnRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	task := h.workingOnATask("implement the plan")
	restartWithNoShim(h)
	h.wantState(StateWorking)

	counted := &stateAsks{Conn: h.conn}
	h.conns.Register(h.token, counted)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
	h.must(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: true})
	for range 3 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	h.wantPrompts(1)
	if asks := counted.asks.Load(); asks != 0 {
		t.Fatalf("the restored claim's agent was asked %d times whether its turn runs, want never", asks)
	}
	if p := h.claim().Pending; p == nil || p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the hello and the sweeps pending = %+v, want the turn's confirmed task %s kept", p, task)
	}

	h.conn.FailGetState(nil)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.claim().Pending; p == nil || p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the turn's end pending = %+v, want the turn's task %s held for its own result", p, task)
	}
}

// restoredUnnumbered restarts a claim working on a task with no shim connected, and counts the
// asks of its agent whether its turn runs. Its shim, from before numbered turn ends, has not yet
// said hello.
func restoredUnnumbered(t *testing.T) (*harness, *stateAsks, string) {
	t.Helper()
	h := newHarness(t)
	task := h.workingOnATask("implement the plan")
	restartWithNoShim(h)
	h.wantState(StateWorking)
	counted := &stateAsks{Conn: h.conn}
	h.conns.Register(h.token, counted)
	return h, counted, task
}

func TestARestoredTurnOfAShimThatNumbersNoTurnEndEndsAtItsHelloWhenItsAgentIsInNoTurn(t *testing.T) {
	t.Parallel()
	h, counted, _ := restoredUnnumbered(t)
	h.conn.SetStreaming(false)

	h.must(StreamHello{Claim: h.token, Generation: h.generation()})

	h.wantState(StateIdle)
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("the agent was asked %d times whether its turn runs, want once, at the hello", asks)
	}
	if lines := h.logs.lines("the turn of the working row is over"); len(lines) != 1 {
		t.Errorf("turn-over lines = %v, want one", lines)
	}
}

func TestAnUnansweredAskOfARestoredTurnIsAskedAgainAtEachObservation(t *testing.T) {
	t.Parallel()
	h, counted, _ := restoredUnnumbered(t)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	for range 3 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	if asks := counted.asks.Load(); asks != 4 {
		t.Fatalf("the agent was asked %d times whether its turn runs, want 4: at the hello and at each of 3 observations", asks)
	}
	if lines := h.logs.lines("did not say whether the turn of the working row is over"); len(lines) != 4 {
		t.Errorf("unanswered lines = %v, want one for each ask", lines)
	}

	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
	h.advance(testProbe)
	h.observe(runtime.Alive)

	h.wantState(StateIdle)
	if asks := counted.asks.Load(); asks != 5 {
		t.Fatalf("the agent was asked %d times whether its turn runs, want 5: the answer came at the fifth", asks)
	}
}

func TestARestoredTurnWhoseAgentIsStreamingStaysWorkingAndIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	h, counted, task := restoredUnnumbered(t)
	h.conn.SetStreaming(true)

	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	for range 3 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	h.wantPrompts(1)
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("the agent was asked %d times whether its turn runs, want once: its answer that the turn runs settles it", asks)
	}

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.claim().Pending; p == nil || p.ID != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the turn's end pending = %+v, want the turn's task %s held for its own result", p, task)
	}
}

// An ask that goes unanswered ends with its process: the relaunched process's turn is its own,
// and its end comes on its stream, even from a shim that numbers no turn end.
func TestAnUnansweredAskOfARestoredTurnEndsWithItsProcess(t *testing.T) {
	t.Parallel()
	h, counted, _ := restoredUnnumbered(t)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("fixture: the agent was asked %d times at the hello, want once", asks)
	}

	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	h.register()
	h.ready()
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
	asked := counted.asks.Load()
	for range 2 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	if asks := counted.asks.Load(); asks != asked {
		t.Fatalf("the relaunched process's agent was asked %d times whether its turn runs, want never", asks-asked)
	}
}
