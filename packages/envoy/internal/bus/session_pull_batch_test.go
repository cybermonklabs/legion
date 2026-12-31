package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func ensuredSession(t *testing.T, consumers *SessionConsumers, sessionID string) string {
	t.Helper()
	agent := contracts.LegacyAgentSubject(sessionID)
	if _, err := consumers.Ensure(testwait.Context(t), sessionID, []string{agent}, 0); err != nil {
		t.Fatalf("ensure the consumer of %s: %v", sessionID, err)
	}
	return agent
}

func (tap *requestTap) requireBatches(t *testing.T, want ...int) {
	t.Helper()
	for i, batch := range want {
		what := fmt.Sprintf("the pull's next request, %d of %d,", i+1, len(want))
		if got := pullRequestOf(t, tap.next(t, what)).Batch; got != batch {
			t.Fatalf("%s asked for %d messages, want %d", what, got, batch)
		}
	}
}

func TestAPullAsksForTwiceAsManyAfterAFilledRequestAndForAsManyAfterOneThatRanOut(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_batches"
	agent := ensuredSession(t, consumers, session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", fixedName(t, session)))
	consumers.pullExpires, consumers.pullHeartbeat = time.Second, 400*time.Millisecond
	consumers.pullClock = clocktest.New(time.Now())
	var stored []uint64
	for i := range 3 {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprintf("unread %d", i)))
	}
	pull := pullSession(t, consumers, session)
	for _, seq := range stored {
		if msg := next(t, pull); msg.StreamSeq != seq {
			t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, seq)
		}
	}
	later := make(chan nextAnswer, 1)
	go func() {
		msg, err := pull.Next(testwait.Context(t))
		later <- nextAnswer{msg, err}
	}()
	tap.requireBatches(t, 1, 2, 4, 4)
	seq := publishStored(t, owner, agent, "after a request that ran out")
	if got := testwait.Receive(t, "the message stored after a request that ran out", later); got.err != nil || got.msg.StreamSeq != seq {
		t.Fatalf("the pull handed on sequence %d, %v; want %d", got.msg.StreamSeq, got.err, seq)
	}
}

func TestAPullHoldsItsRequestWhileAFrameWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		end   func(t *testing.T, consumers *SessionConsumers, pull *SessionPull, cancel context.CancelFunc)
		asks  int
		ended error
	}{
		{name: "the session answers", asks: SessionConsumerMaxAckPending, end: func(_ *testing.T, _ *SessionConsumers, pull *SessionPull, _ context.CancelFunc) {
			pull.FrameAnswered(false)
		}},
		{name: "the listener withholds the frame", asks: 2, end: func(_ *testing.T, _ *SessionConsumers, pull *SessionPull, _ context.CancelFunc) {
			pull.FrameAnswered(true)
		}},
		{name: "the caller's context ends", ended: context.Canceled, end: func(_ *testing.T, _ *SessionConsumers, _ *SessionPull, cancel context.CancelFunc) {
			cancel()
		}},
		{name: "the connection is lost", ended: ErrSessionPullReconnected, end: func(t *testing.T, consumers *SessionConsumers, _ *SessionPull, _ context.CancelFunc) {
			if err := consumers.ForceReconnect(); err != nil {
				t.Errorf("reconnect: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			const session = "ses_pull_holds"
			agent := ensuredSession(t, consumers, session)
			tap := tapRequests(t, consumerAPI("MSG.NEXT", fixedName(t, session)))
			beats := clocktest.New(time.Now())
			consumers.pullClock = beats
			first, second := publishStored(t, owner, agent, "first"), publishStored(t, owner, agent, "second")
			pull := pullSession(t, consumers, session)
			if msg := next(t, pull); msg.StreamSeq != first {
				t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, first)
			}
			pull.FrameSent()
			beats.Advance(10 * consumers.pullHeartbeat)
			holds := make(chan struct{}, 1)
			pull.beforeWait = func() {
				select {
				case holds <- struct{}{}:
				default:
				}
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answered := make(chan nextAnswer, 1)
			go func() {
				msg, err := pull.Next(ctx)
				answered <- nextAnswer{msg, err}
			}()
			select {
			case <-holds:
			case got := <-answered:
				t.Fatalf("the pull that a frame waits on, silent for ten heartbeats, answered sequence %d, %v; want it to hold", got.msg.StreamSeq, got.err)
			}
			tap.requireBatches(t, 1)
			row.end(t, consumers, pull, cancel)
			got := testwait.Receive(t, "the pull's Next to end", answered)
			if row.ended != nil {
				if !errors.Is(got.err, row.ended) {
					t.Fatalf("the holding pull ended with %v, want %v", got.err, row.ended)
				}
				return
			}
			if got.err != nil || got.msg.StreamSeq != second {
				t.Fatalf("the pull handed on sequence %d, %v; want %d", got.msg.StreamSeq, got.err, second)
			}
			tap.requireBatches(t, row.asks)
		})
	}
}

func TestAPullTakesAllThatARestartPutBackThoughTheConsumerNowTakesFewer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session, putBack, most = "ses_pull_put_back", 20, 16
	agent := ensuredSession(t, consumers, session)
	var stored []uint64
	for i := range putBack {
		stored = append(stored, publishStored(t, owner, agent, fmt.Sprintf("unread %d", i)))
	}
	ended := pullSession(t, consumers, session)
	for range putBack {
		next(t, ended)
	}
	ended.Stop()
	consumers.SetMaxAckPending(most)
	start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
	if err != nil || start.Requeued != putBack {
		t.Fatalf("the restart put %d messages back, %v; want %d", start.Requeued, err, putBack)
	}
	later := publishStored(t, owner, agent, "stored after the restart")
	tap := tapRequests(t, consumerAPI("MSG.NEXT", start.Name))
	pull, err := consumers.Pull(ctx, session, start.Name, PullRequeued(start.Requeued))
	if err != nil {
		t.Fatalf("pull what the restart put back: %v", err)
	}
	t.Cleanup(pull.Stop)
	if came, err := pull.AwaitRequeued(ctx, start); err != nil || came != putBack {
		t.Fatalf("%d of the messages put back came, %v; want %d", came, err, putBack)
	}
	for _, seq := range stored {
		msg := next(t, pull)
		if msg.StreamSeq != seq {
			t.Fatalf("the pull handed on sequence %d, want %d", msg.StreamSeq, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("acknowledge %d: %v", seq, err)
		}
	}
	if msg := next(t, pull); msg.StreamSeq != later {
		t.Fatalf("behind what was put back the pull handed on sequence %d, want %d", msg.StreamSeq, later)
	}
	tap.requireBatches(t, putBack, 2*putBack)
}
