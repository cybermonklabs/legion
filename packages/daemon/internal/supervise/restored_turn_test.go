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
	h.must(StreamTurnEnd{Claim: h.token})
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

	h.must(StreamTurnEnd{Claim: h.token})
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

// refusedUnnumbered is restoredUnnumbered on a store that can refuse the machine's writes.
func refusedUnnumbered(t *testing.T) (*harness, *refusingStore, *stateAsks) {
	t.Helper()
	h, s := refusingHarness(t, queuedClaim())
	h.workingOnATask("implement the plan")
	restartWithNoShim(h)
	h.wantState(StateWorking)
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
	wantReread(h)
	h.wantState(StateWorking)
	h.conn.FailGetState(nil)
	h.conn.SetStreaming(false)
}

// A hello that comes while the machine owes a read of its row decides nothing, but what it says
// of the shim stays: after the read, the turn of the working row is asked about.
func TestAHelloWhileAReadIsOwedStillSaysTheShimNumbersNoTurnEnd(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedUnnumbered(t)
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

// A rebuild after a refused write reads the working row again and keeps what the connected
// shim's hello said, so the turn is asked about again.
func TestARebuildAfterARefusedWriteKeepsTheAskOfARestoredTurn(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedUnnumbered(t)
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
	h.workingOnATask("implement the plan")
	row := h.store.load(h.token)
	row.LastTurnEnd = row.LastTurnStart.Add(time.Second)
	if _, err := h.store.PutClaim(h.ctx, row); err != nil {
		t.Fatal(err)
	}
	restartWithNoShim(h)
	h.wantState(StateWorking)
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

// A rebuild after a refused write whose row records another process forgets what the hello of the
// machine's process said: the shim of the row's process has not said hello to this machine.
func TestARebuildForgetsWhatAHelloSaidWhereTheRowRecordsAnotherProcess(t *testing.T) {
	t.Parallel()
	h, s, counted := refusedUnnumbered(t)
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
	h, s, counted := refusedUnnumbered(t)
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

func TestAHelloBeforeReadySaysWhetherTheShimNumbersItsTurnEnds(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateShimConnected, StateRegistered} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(state)
			for _, turnEnds := range []bool{false, true} {
				h.must(StreamHello{Claim: h.token, Generation: h.generation(), TurnEnds: turnEnds})
				h.wantState(state)
				h.m.mu.Lock()
				unnumbered := h.m.unnumberedShim
				h.m.mu.Unlock()
				if unnumbered == turnEnds {
					t.Fatalf("after a hello with turnEnds %t the shim numbers no turn end = %t, want %t", turnEnds, unnumbered, !turnEnds)
				}
			}
		})
	}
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
