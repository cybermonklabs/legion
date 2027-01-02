package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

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

// workingRestored restarts the daemon over a claim whose agent is in a turn, with no shim connected: the
// daemon start builds the claim from its working row, and its shim has not said hello to the new daemon yet.
func workingRestored(h *harness) {
	h.t.Helper()
	h.conns.Remove(h.token)
	h.restart()
	h.wantState(StateWorking)
}

// restoredTurn is a claim built from a working row at a daemon start whose turn it has not seen end, with
// a connection that counts the asks of its agent whether its turn runs.
func restoredTurn(t *testing.T) (*harness, *stateAsks) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateWorking)
	workingRestored(h)
	counted := &stateAsks{Conn: h.conn}
	h.conns.Register(h.token, counted)
	return h, counted
}

func TestARestoredTurnEndsAtItsHelloWhenItsAgentIsInNoTurn(t *testing.T) {
	t.Parallel()
	h, counted := restoredTurn(t)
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
	h, counted := restoredTurn(t)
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
	h, counted := restoredTurn(t)
	h.conn.SetStreaming(true)

	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	for range 3 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("the agent was asked %d times whether its turn runs, want once: its answer that the turn runs settles it", asks)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
}

func TestAnUnansweredAskOfARestoredTurnEndsWithItsProcess(t *testing.T) {
	t.Parallel()
	h, counted := restoredTurn(t)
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

// refusedRestoredTurn is restoredTurn on a store that can refuse the machine's writes.
func refusedRestoredTurn(t *testing.T) (*harness, *refusingStore, *stateAsks) {
	t.Helper()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateWorking)
	workingRestored(h)
	counted := &stateAsks{Conn: h.conn}
	h.conns.Register(h.token, counted)
	return h, s, counted
}

// oweARead refuses the write of a turn's end and fails the read after it, so the machine decides
// nothing until it reads its row again.
func oweARead(h *harness, s *refusingStore) {
	h.t.Helper()
	h.store.fail("ReadClaim", brokenConnection())
	s.refuseCalls("PutClaim")
	_ = h.handle(StreamTurnEnd{Claim: h.token})
	h.m.mu.Lock()
	owed := h.m.rereadOwed
	h.m.mu.Unlock()
	if owed == "" {
		h.t.Fatal("fixture: the refused turn's end owes no read of the row")
	}
}

// readAgain lets the store answer, reads the row again, and has the agent in no turn.
func readAgain(h *harness, s *refusingStore) {
	h.t.Helper()
	s.refuseWhere(nil)
	h.store.fail("ReadClaim", nil)
	h.advance(testProbe)
	if lines := h.records.of(RereadLine); len(lines) != 1 {
		h.t.Fatalf("fixture: the read after the refused write was logged %d times, want once: the machine was not built again from the store", len(lines))
	}
	h.wantState(StateWorking)
	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
}

// A hello that comes while the machine owes a read of its row decides nothing, but that it came
// stays: after the read, the turn of the working row is asked about.
func TestAHelloWhileAReadIsOwedStillLetsTheRestoredTurnBeAsked(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedRestoredTurn(t)
	oweARead(h, s)
	_ = h.handle(StreamHello{Claim: h.token, Generation: h.generation()})
	readAgain(h, s)
	if asks := counted.asks.Load(); asks != 0 {
		t.Fatalf("fixture: the agent was asked %d times while the read was owed, want never", asks)
	}

	h.advance(testProbe)
	h.observe(runtime.Alive)

	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("the agent was asked %d times whether the turn of the working row runs, want once", asks)
	}
	h.wantState(StateIdle)
}

// A rebuild after a refused write reads the working row again and keeps that the connected shim
// said hello, so the turn is asked about again.
func TestARebuildAfterARefusedWriteKeepsTheAskOfARestoredTurn(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedRestoredTurn(t)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("fixture: the agent was asked %d times at the hello, want once", asks)
	}
	oweARead(h, s)
	readAgain(h, s)

	h.advance(testProbe)
	h.observe(runtime.Alive)

	if asks := counted.asks.Load(); asks != 2 {
		t.Fatalf("the agent was asked %d times whether its turn runs, want twice: at the hello and after the rebuild", asks)
	}
	h.wantState(StateIdle)
}

// A turn that starts on a working row whose last turn ended (the claim worked for a compaction
// the restart lost) is a turn this daemon saw start, and its end comes on its stream: the ask ends.
func TestATurnThatStartsWithNoOpenTurnEndsTheAskOfARestoredTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	row := h.store.load(h.token)
	row.LastTurnEnd = row.LastTurnStart.Add(time.Second)
	if _, err := h.store.PutClaim(h.ctx, row); err != nil {
		t.Fatal(err)
	}
	workingRestored(h)
	counted := &stateAsks{Conn: h.conn}
	h.conns.Register(h.token, counted)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("fixture: the agent was asked %d times at the hello, want once", asks)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
	for range 2 {
		h.advance(testProbe)
		h.observe(runtime.Alive)
	}

	h.wantState(StateWorking)
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("the agent was asked %d times after the turn started, want never", asks-1)
	}
}

// A rebuild after a refused write whose row records another process forgets the hello of the
// machine's process: the shim of the row's process has not said hello to this machine.
func TestARebuildForgetsWhatAHelloSaidWhereTheRowRecordsAnotherProcess(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedRestoredTurn(t)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("fixture: the agent was asked %d times at the hello, want once", asks)
	}
	oweARead(h, s)
	row := h.store.load(h.token)
	other := *row.Locator
	other.Incarnation += "-another"
	row.Locator = &other
	if _, err := h.store.PutClaim(h.ctx, row); err != nil {
		t.Fatal(err)
	}
	readAgain(h, s)
	if loc := h.locator(); loc.Incarnation != other.Incarnation {
		t.Fatalf("fixture: after the read the claim records incarnation %s, want the row's %s", loc.Incarnation, other.Incarnation)
	}

	h.advance(testProbe)
	h.observe(runtime.Alive)

	if asks := counted.asks.Load(); asks != 1 {
		t.Fatalf("the agent was asked %d times after the rebuild onto another process, want never", asks-1)
	}
}

// A hello of another generation that comes while a read is owed says nothing of the claim's shim.
func TestAHelloOfAnotherGenerationWhileAReadIsOwedSaysNothingOfTheShim(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedRestoredTurn(t)
	oweARead(h, s)
	_ = h.handle(StreamHello{Claim: h.token, Generation: h.generation() + 1})
	readAgain(h, s)

	h.advance(testProbe)
	h.observe(runtime.Alive)

	if asks := counted.asks.Load(); asks != 0 {
		t.Fatalf("the agent was asked %d times after a hello of another generation, want never", asks)
	}
	h.wantState(StateWorking)
}

func TestAfterARestartATurnStillRunningStaysWorking(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.restart()
	h.conn.SetStreaming(true)

	h.connect()

	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
}
