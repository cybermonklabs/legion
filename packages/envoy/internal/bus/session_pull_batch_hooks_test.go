//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			testwait.Until(t, "the server's 409 Batch Completed after the first message", func() (string, bool) {
				pull.mu.Lock()
				defer pull.mu.Unlock()
				for _, msg := range pull.queue {
					if status, description := pullStatus(msg); status == pullStatusConflict && description == pullBatchCompleted {
						return "the pull holds it", true
					}
				}
				return fmt.Sprintf("the pull holds %d answers, none of them the 409", len(pull.queue)), false
			})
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
