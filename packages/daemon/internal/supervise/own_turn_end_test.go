package supervise

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheStreamsEndOfAnOwnTurnRetriesThePhaseTask(t *testing.T) {
	t.Parallel()

	t.Run("a sweep leaves the turn to the stream, whose end sends the unread task again", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.wantState(StateWorking)

		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: testToken})

		h.conn.SetStreaming(false)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
		h.wantState(StateWorking)

		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)

		h.must(StreamTurnStart{Claim: testToken})
	})

	t.Run("a delivered end still retries", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})

		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
	})

	t.Run("an operator's stop and retry with a new connection racing an own turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.wantState(StateWorking)

		h.must(StreamTurnStart{Claim: testToken})

		h.conn.SetStreaming(false)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		h.wantState(StateQueued)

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
		if len(sent) != 1 {
			t.Fatalf("sends after ready = %d (%+v), want one with the task", len(sent), sent)
		}

		h.must(StreamTurnStart{Claim: testToken})

		conn2.SetStreaming(false)
		conn2.FailPrompt(nil)
		h.must(StreamTurnEnd{Claim: testToken})

		sent = conn2.Prompts()
		if len(sent) != 2 {
			t.Fatalf("sends after the turn's end = %d (%+v), want two, the second with the task", len(sent), sent)
		}
		h.wantState(StateIdle)
	})

	t.Run("own start before the busy refusal", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)

		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantState(StateWorking)

		for range 4 {
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
	})

	t.Run("a task queued during an own turn waits for that turn's end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)

		h.conn.SetStreaming(false)
		h.observe(runtime.Alive)
		h.wantState(StateWorking)

		h.must(StreamTurnEnd{Claim: testToken})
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
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if got := conn.acked(); !slices.Equal(got, []uint64{1}) {
		t.Fatalf("acknowledged %v once the turn end was taken, want [1]", got)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateWorking)
	if got := conn.acked(); !slices.Equal(got, []uint64{1, 1}) {
		t.Fatalf("acknowledged %v after the shim sent turn end 1 again, want [1 1]: the shim holds what is not acknowledged", got)
	}

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if got := conn.acked(); !slices.Equal(got, []uint64{1, 1, 2}) {
		t.Fatalf("acknowledged %v, want [1 1 2]", got)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if got := conn.acked(); !slices.Equal(got, []uint64{1, 1, 2}) {
		t.Fatalf("acknowledged %v after an end of an older shim, which numbers none, want [1 1 2]", got)
	}
}

// inATurnOfTheNextRun gives a claim whose run has ended its turn 1, whose process a repoint then
// replaced, and whose new run is in a turn.
func inATurnOfTheNextRun(t *testing.T) (h *harness, ran, fresh uint64) {
	t.Helper()
	h = newHarness(t)
	h.reach(StateIdle)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	ran = h.generation()
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.observe(runtime.StaleAddress)
	if fresh = h.generation(); fresh == ran {
		t.Fatalf("the claim still runs generation %d, want the repoint to raise it", ran)
	}
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: fresh, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability")})
	h.must(RequestReady{Claim: h.token, Generation: fresh, Session: session})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	return h, ran, fresh
}

func TestAFreshRunsTurnEndsAfterAStaleEndOfAnEarlierRunWasTakenUnderThatEarlierRun(t *testing.T) {
	t.Parallel()
	h, _, _ := inATurnOfTheNextRun(t)

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateWorking)

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
}

func TestAnUnseenTurnEndOfARunTheClaimHasLeftEndsNoTurnOfTheRunItRunsNow(t *testing.T) {
	t.Parallel()
	h, _, _ := inATurnOfTheNextRun(t)

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateWorking)
}
