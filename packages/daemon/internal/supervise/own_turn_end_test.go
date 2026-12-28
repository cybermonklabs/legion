package supervise

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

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
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch waits for the turn's end")
	}
	ran := h.generation()

	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})

	fresh := h.generation()
	if fresh == ran {
		t.Fatalf("the claim still runs generation %d, want the relaunch the turn's end caused to raise it", ran)
	}
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: PodUpdateContract})
	h.must(RequestReady{Claim: h.token, Generation: fresh, Session: session})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	h.mustQuiet(StreamTurnEnd{Claim: h.token, Number: 1, Generation: fresh})

	h.wantState(StateIdle)
}

func TestAFreshRunsTurnEndsAfterAStaleEndOfAnEarlierRunWasTakenUnderThatEarlierRun(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	ran := h.generation()
	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})
	fresh := h.generation()
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: PodUpdateContract})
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
	h := updateHarness(t, PodUpdateContract-2)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.PluginContract = PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	ran := h.generation()
	h.must(StreamTurnEnd{Claim: h.token, Number: 1, Generation: ran})
	fresh := h.generation()
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: PodUpdateContract})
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
