//go:build testhooks

package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAFastBatchIsNotClosedOnALifeNatsGoReportedLostBeforeItsListenerTookIt(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	life := w.lifeEnded()
	held, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	hold := sync.OnceFunc(func() { close(held) })
	taken := func() {
		hold()
		<-release
	}
	lifeOf(w.conn).reportTaken.Store(&taken)
	proxy.Cut()
	testwait.Receive(t, "the connection's listener to hold the report of its loss", held)
	if !lifeCurrent(life) {
		t.Fatal("control: the window's life ended before the listener took the report of its loss")
	}
	publisher := &heldClose{closing: make(chan struct{}), ended: make(chan error, 1)}
	ids, answered := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(answered)
		ids <- goroutinetest.ID()
		w.closeBatch(context.Background(), publisher, life, publishAcknowledgementTimeout)
	}()
	id := testwait.Receive(t, "the closer's goroutine", ids)
	testwait.Until(t, "the close to wait for the report, or to be made", func() (string, bool) {
		select {
		case <-publisher.closing:
			return "the close was made", true
		default:
			return "the close has neither been made nor waited", waitsForTheDrain(id)
		}
	})
	letGo()
	testwait.Receive(t, "the closer to return", answered)
	select {
	case <-publisher.closing:
		t.Fatal("the batch was closed on a connection nats.go had reported lost, where a reconnect can carry its empty message to a server that stores it")
	default:
	}
}

func TestAFastBatchBegunAfterALossItsListenerHasNotTakenSendsNothing(t *testing.T) {
	t.Parallel()
	w, _ := pinnedThroughProxy(t)
	if _, err := w.batchGate(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, letDrain := reconnectHoldingTheDropReport(t, w.conn, func() {})
	asker := goroutinetest.ID()
	ended := w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:3])).Outcome
	testwait.Until(t, "the batch to wait for the report of the loss, or to end", func() (string, bool) {
		if len(ended) > 0 {
			return "the batch ended", true
		}
		return "the batch has neither ended nor waited", batchWaitsForTheDrain(asker)
	})
	letDrain()
	outcome := testwait.Receive(t, "the batch begun after the loss", ended)
	if held := storedMessages(t, w.client); !errors.Is(outcome.Err, ErrUnavailable) || outcome.Sent != 0 || held != 0 {
		t.Fatalf("the batch begun once its window's connection was lost and back = %+v with %d messages in the stream, want %v with nothing sent", outcome, held, ErrUnavailable)
	}
}

// The core subscription on the owner's subject sees every message published there, so it shows an
// empty one that the test's server, which knows fast batches, would not store.
func TestALostFastBatchIsEndedWithNoWriteOnItsSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		atClose  bool
		attempts int32
		want     error
		sent     int
	}{
		{"lost between two of its messages", false, 0, ErrUnavailable, 2},
		{"lost as its close begins", true, 0, ErrNotAcknowledged, 3},
		{"lost while NATS stays away through three attempts", false, 3, ErrUnavailable, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			owner, err := ConnectOwningStream([]string{url})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			setStreamAllowsBatches(t, owner.Conn, true)
			observer := testnats.Connect(t, url)
			published := make(chan *nats.Msg, 16)
			if _, err := observer.ChanSubscribe(replyPathEnvelope(1).Topic, published); err != nil {
				t.Fatal(err)
			}
			if err := observer.Flush(); err != nil {
				t.Fatal(err)
			}

			proxy := testnats.StartProxy(t, url)
			var older atomic.Bool
			var failed atomic.Int32
			rp, err := DialReplyPath([]string{proxy.URL()}, liveInbox, nil, WithName(t.Name()), WithConnectInBackground(), WithReconnectWait(10*time.Millisecond),
				WithReconnectErrClock(func() time.Time {
					failed.Add(1)
					return time.Now()
				}),
				WithConnectedVersion(func(context.Context, *nats.Conn) (string, error) {
					if older.Load() {
						return "2.10.29", nil
					}
					return "2.15.4", nil
				}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rp.Close)
			requireConfirmed(t, rp, "once DialReplyPath returned")
			w := rp.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			if _, err := w.batchGate(t.Context()); err != nil {
				t.Fatal(err)
			}
			conn, life, before := w.conn, w.lifeEnded(), w.conn.NumSubscriptions()
			publisher := &interruptedBatch{atClose: row.atClose, interrupt: func() {
				older.Store(true)
				proxy.Cut()
				<-life
			}}
			publisher.publishFor(w)
			outcome := testwait.Receive(t, "the batch whose connection was lost", w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:3])).Outcome)
			if !errors.Is(outcome.Err, row.want) || outcome.Sent != row.sent {
				t.Fatalf("the batch %s = %+v, want %v with Sent %d", row.name, outcome, row.want, row.sent)
			}
			if publisher.IsClosed() || conn.NumSubscriptions() != before+1 {
				t.Fatalf("control: with NATS away the lost batch is closed %t with %d subscriptions, want it open with its own beside %d", publisher.IsClosed(), conn.NumSubscriptions(), before)
			}
			failed.Store(0)
			testwait.Until(t, "the client's failed attempts to reconnect", func() (int32, bool) {
				count := failed.Load()
				return count, count >= row.attempts
			})
			proxy.Restore()
			testwait.UntilChanged(t, "the fence to open on the next life", func() (ReplyPathStatus, bool, <-chan struct{}) {
				changed := rp.ConnectionChanged()
				return rp.Status(), rp.Connected(), changed
			})
			testwait.Until(t, "the lost batch to end with its subscription", func() (int, bool) {
				open := conn.NumSubscriptions()
				return open, publisher.IsClosed() && open == before
			})
			if rp.client.Connection() != conn {
				t.Fatal("the reply path's connection was replaced, want the one that was lost to reconnect")
			}
			var stopped *BatchStopError
			later := testwait.Receive(t, "a batch on the next life", rp.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:3])).Outcome)
			if !errors.As(later.Err, &stopped) || !errors.Is(stopped.Cause, ErrServerTakesNoBatch) || later.Sent != 0 {
				t.Fatalf("control: a batch on the next life = %+v, want it refused unsent as on a server before 2.14", later)
			}
			sendOnce(t, rp)
			for {
				msg := testwait.Receive(t, "the send on the next life to reach the owner's subject", published)
				if len(msg.Data) == 0 {
					t.Fatalf("an empty message was published on the owner's subject %s with reply %q", msg.Subject, msg.Reply)
				}
				if strings.Contains(string(msg.Data), replyPathEnvelope(1).EventID) {
					break
				}
			}
		})
	}
}
