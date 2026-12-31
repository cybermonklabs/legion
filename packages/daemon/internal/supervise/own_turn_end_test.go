package supervise

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheStreamsEndOfAnOwnTurnRetriesThePhaseTask(t *testing.T) {
	t.Parallel()

	t.Run("a sweep leaves the turn to the stream, whose end sends the unread task again", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID

		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: testToken})
		if busy, _ := h.marks(); busy {
			t.Fatal("busyTurn should be cleared after the own start")
		}

		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		h.wantState(StateWorking)
		h.wantPrompts(1)

		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the second send's delivery id = %s, want the same %s", sent[1].DeliveryID, task)
		}
		h.wantState(StateIdle)

		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatal("the task should not be confirmed until its own start")
		}

		h.must(StreamTurnStart{Claim: testToken, DeliveryID: task})
		if p := h.pending(); p.ConfirmedAt.IsZero() {
			t.Fatal("the task should be confirmed after its own start")
		}
	})

	t.Run("a delivered end still retries", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID
		h.must(StreamTurnStart{Claim: testToken})

		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		sent := h.wantPrompts(2)
		if sent[1].DeliveryID != task {
			t.Fatalf("the send after the turn ended = %s, want the same %s", sent[1].DeliveryID, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("an operator's stop and retry with a new connection racing an own turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(1)
		h.wantState(StateWorking)
		task := h.pending().ID

		h.must(StreamTurnStart{Claim: testToken})

		h.conn.SetStreaming(false)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		h.wantState(StateQueued)
		if p := h.claim().Pending; p == nil || p.ID != task {
			t.Fatalf("the stopped worker holds %+v, want the task %s kept for the retry", p, task)
		}

		h.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator})
		h.wantState(StateLaunching)
		conn2 := fake.NewConn()
		h.conns.Register(testToken, conn2)
		conn2.SetStreaming(true)
		conn2.FailPrompt(busyRefusal())
		h.must(StreamHello{Claim: testToken, Generation: h.generation()})
		h.register()
		h.ready()
		h.wantState(StateWorking)
		sent := conn2.Prompts()
		if len(sent) != 1 || sent[0].DeliveryID != task {
			t.Fatalf("sends after ready = %d (%+v), want one with the task %s", len(sent), sent, task)
		}

		h.must(StreamTurnStart{Claim: testToken})
		if busy, _ := h.marks(); busy {
			t.Fatal("busyTurn should be cleared after the own start on the new connection")
		}

		conn2.SetStreaming(false)
		conn2.FailPrompt(nil)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})

		sent = conn2.Prompts()
		if len(sent) != 2 || sent[1].DeliveryID != task {
			t.Fatalf("sends after the turn's end = %d (%+v), want two, the second with the task %s", len(sent), sent, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("own start before the busy refusal", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		gated := newGatedConn()
		gated.SetStreaming(true)
		gated.FailPrompt(busyRefusal())
		h.conns.Register(testToken, gated)
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the send", gated.entered)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			gated.release <- struct{}{}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantState(StateWorking)
		task := h.pending().ID
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatal("the task should not be confirmed before its own start")
		}
		if sent := gated.Prompts(); len(sent) != 1 {
			t.Fatalf("sends = %d, want one (the busy-refused send)", len(sent))
		}

		gated.SetStreaming(false)
		gated.FailPrompt(nil)
		for range 4 {
			gated.release <- struct{}{}
		}
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		sent := gated.Prompts()
		if len(sent) != 2 || sent[1].DeliveryID != task {
			t.Fatalf("sends after the turn's end = %d (%+v), want two, the second with the task %s", len(sent), sent, task)
		}
		h.wantState(StateIdle)
	})

	t.Run("a task queued during an own turn waits for that turn's end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)

		h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
		h.wantPrompts(0)
		task := h.pending().ID

		h.conn.SetStreaming(false)
		h.observe(runtime.Alive)
		h.wantState(StateWorking)
		h.wantPrompts(0)

		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		sent := h.wantPrompts(1)
		if sent[0].DeliveryID != task {
			t.Fatalf("sent delivery %s, want %s", sent[0].DeliveryID, task)
		}
		h.wantState(StateIdle)
	})
}

type ackingConn struct {
	*fake.Conn
	mu   sync.Mutex
	acks []uint64
}

func (c *ackingConn) AckTurnEnd(_ context.Context, turnEnd uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acks = append(c.acks, turnEnd)
	return nil
}

func (c *ackingConn) acked() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.acks)
}

func TestATurnEndTheShimSendsAgainIsTakenOnceAndAcknowledgedEachTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	conn := &ackingConn{Conn: h.conn}
	h.conns.Register(testToken, conn)

	h.must(StreamTurnStart{Claim: testToken})
	h.mustQuiet(StreamTurnEnd{Claim: testToken, Number: 1})
	h.wantState(StateIdle)
	if got := conn.acked(); !slices.Equal(got, []uint64{1}) {
		t.Fatalf("acknowledged %v once the turn end was taken, want [1]", got)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	h.must(RequestDeliver{Claim: testToken, Task: "the phase task", Phase: phase.Implementing, Generation: 7, Entry: 2})
	h.wantPrompts(0)
	task := h.pending().ID

	h.mustQuiet(StreamTurnEnd{Claim: testToken, Number: 1})
	h.wantState(StateWorking)
	h.wantPrompts(0)
	if got := conn.acked(); !slices.Equal(got, []uint64{1, 1}) {
		t.Fatalf("acknowledged %v after the shim sent turn end 1 again, want [1 1]: the shim holds what is not acknowledged", got)
	}

	h.mustQuiet(StreamTurnEnd{Claim: testToken, Number: 2})
	h.wantState(StateIdle)
	if sent := h.wantPrompts(1); sent[0].DeliveryID != task {
		t.Fatalf("sent delivery %s once the later turn ended, want %s", sent[0].DeliveryID, task)
	}
	if got := conn.acked(); !slices.Equal(got, []uint64{1, 1, 2}) {
		t.Fatalf("acknowledged %v, want [1 1 2]", got)
	}

	h.must(StreamTurnStart{Claim: testToken, DeliveryID: task})
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if got := conn.acked(); !slices.Equal(got, []uint64{1, 1, 2}) {
		t.Fatalf("acknowledged %v after an end of an older shim, which numbers none, want [1 1 2]", got)
	}
}

func TestTheFirstTurnEndOfAFreshShimEndsItsTurnAfterARelaunchTheTurnsOwnEndCaused(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, podUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch waits for the turn's end")
	}
	ran := h.generation()
	h.oweNextTask()

	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})

	fresh := h.generation()
	if fresh == ran {
		t.Fatalf("the claim still runs generation %d, want the relaunch the turn's end caused to raise it", ran)
	}
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: podUpdateContract})
	h.must(RequestReady{Claim: h.token, Generation: fresh, Session: session})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	h.mustQuiet(StreamTurnEnd{Claim: h.token, Number: 1, Generation: fresh})

	h.wantState(StateIdle)
}

func TestAFreshRunsTurnEndsAfterAStaleEndOfAnEarlierRunWasTakenUnderThatEarlierRun(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, podUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	ran := h.generation()
	h.oweNextTask()
	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})
	fresh := h.generation()
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: podUpdateContract})
	h.must(RequestReady{Claim: h.token, Generation: fresh, Session: session})

	if took := h.m.turnEndTaken; took.generation != ran {
		t.Fatalf("the end of run %d was taken under run %d, want the run that sent it", ran, took.generation)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})

	h.wantState(StateWorking)

	h.mustQuiet(StreamTurnEnd{Claim: h.token, Number: 1, Generation: fresh})

	h.wantState(StateIdle)
}
func TestAnUnseenTurnEndOfARunTheClaimHasLeftEndsNoTurnOfTheRunItRunsNow(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, podUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = podUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	ran := h.generation()
	h.oweNextTask()
	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})
	fresh := h.generation()
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: podUpdateContract})
	h.must(RequestReady{Claim: h.token, Generation: fresh, Session: session})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	h.must(StreamTurnEnd{Claim: h.token, Number: 2, Generation: ran})

	h.wantState(StateWorking)
	if took := h.m.turnEndTaken; took.number != 1 || took.generation != ran {
		t.Fatalf("the machine took turn end %d of run %d, want the run %d end 1 it took before: an end of a run the claim has left is taken for nothing",
			took.number, took.generation, ran)
	}
}
