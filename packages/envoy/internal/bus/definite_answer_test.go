//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heardSend struct {
	name    string
	options func(t *testing.T) []ConnectOption
	start   func(t *testing.T, w *window, item contracts.Envelope, timeout time.Duration) (hear func(), answer <-chan error)
}

func heldRequestFlush(t *testing.T) []ConnectOption {
	released := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(released) }))
	return []ConnectOption{WithBeforeRequestFlush(func() { <-released })}
}

func noSendOptions(*testing.T) []ConnectOption { return nil }

func heardWindowRequest() heardSend {
	return heardSend{
		name:    "a window request",
		options: heldRequestFlush,
		start: func(_ *testing.T, w *window, item contracts.Envelope, timeout time.Duration) (func(), <-chan error) {
			answer := w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: timeout})
			return func() { hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic)) }, answer
		},
	}
}

func heardWindowPublish() heardSend {
	return heardSend{
		name:    "a window publish",
		options: noSendOptions,
		start: func(_ *testing.T, w *window, item contracts.Envelope, _ time.Duration) (func(), <-chan error) {
			answer := w.PublishAsync(item)
			return func() { hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic)) }, answer
		},
	}
}

func heardStoredForward() heardSend {
	return heardSend{
		name:    "a stored forward",
		options: noSendOptions,
		start: func(t *testing.T, w *window, item contracts.Envelope, timeout time.Duration) (func(), <-chan error) {
			pending, err := w.client.StartRequestStoredTo(item.Topic, item, StoredMsgID(item), timeout, Keep{})
			if err != nil {
				t.Fatalf("control: the forward answered %v at its send, want it pending", err)
			}
			answer := make(chan error, 1)
			return func() {
				pending.sent.arm()
				hearPublishRefusal(pending.watch.conn, permissionsViolationOf(item.Topic))
				go func() {
					ack, err := pending.Wait()
					if err == nil && ack.Sequence != 1 {
						err = fmt.Errorf("the stream acknowledged sequence %d, want 1", ack.Sequence)
					}
					answer <- err
				}()
			}, answer
		},
	}
}

func TestAnOriginalAcknowledgementWinsWhileADefiniteRepeatWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []heardSend{heardWindowRequest(), heardWindowPublish(), heardStoredForward()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, proxy := pinnedThroughProxy(t, row.options(t)...)
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			dialing := make(chan struct{}, 1)
			dialIn := func(ctx context.Context) {
				select {
				case dialing <- struct{}{}:
				default:
				}
				<-ctx.Done()
			}
			w.client.definiteDialIn.Store(&dialIn)
			hear, answer := row.start(t, w, internalBatchItems()[0], publishAcknowledgementTimeout)
			testwait.Receive(t, "the stream's acknowledgement of "+row.name+" to be held", held.Held())
			hear()
			testwait.Receive(t, "the repeat for a definite answer to begin its dial", dialing)
			held.Release()
			if err := testwait.Receive(t, "the answer of "+row.name, answer); err != nil {
				t.Fatalf("%s that heard a refusal of its subject answered %v, want the original's acknowledgement, which came while the repeat waited for its dial", row.name, err)
			}
		})
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a window request whose acknowledgement is queued beside the repeat's result", requestAcknowledgedBesideTheRepeat},
		{"a window publish whose acknowledgement is queued beside the repeat's result", publishAcknowledgedBesideTheRepeat},
		{"a window request whose no-responders reply is queued beside the repeat's result", requestRefusedBesideTheRepeat},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

const besideRounds = 20

type besideRig struct {
	w        *window
	proxy    *testnats.Proxy
	open     atomic.Bool
	done     chan struct{}
	selects  chan func() bool
	release  chan struct{}
	flushes  chan struct{}
	expiries chan requestExpiry
	begins   chan (<-chan *nats.Msg)
	futures  chan nats.PubAckFuture
}

type requestExpiry struct {
	expire, settled chan struct{}
}

func startBesideRig(t *testing.T) *besideRig {
	t.Helper()
	r := &besideRig{done: make(chan struct{}), selects: make(chan func() bool), release: make(chan struct{}), flushes: make(chan struct{}),
		expiries: make(chan requestExpiry, 1), begins: make(chan (<-chan *nats.Msg), 1), futures: make(chan nats.PubAckFuture, 1)}
	r.open.Store(true)
	expiry := func(time.Time) (<-chan struct{}, func()) {
		armed := requestExpiry{expire: make(chan struct{}), settled: make(chan struct{})}
		sendUnlessDone(r.done, r.expiries, armed)
		return armed.expire, sync.OnceFunc(func() { close(armed.settled) })
	}
	flush := func() {
		select {
		case <-r.flushes:
		case <-r.done:
		}
	}
	r.w, r.proxy = fencedThroughProxy(t, r.open.Load, WithBeforeRequestFlush(flush), WithRequestExpiry(expiry))
	t.Cleanup(func() { close(r.done) })
	selecting := func(queued func() bool) {
		if sendUnlessDone(r.done, r.selects, queued) {
			select {
			case <-r.release:
			case <-r.done:
			}
		}
	}
	r.w.definiteAnswerSelect.Store(&selecting)
	begins := func(replies <-chan *nats.Msg) { sendUnlessDone(r.done, r.begins, replies) }
	r.w.requestWaitBegins.Store(&begins)
	wait := func(future nats.PubAckFuture) nats.PubAckFuture {
		sendUnlessDone(r.done, r.futures, future)
		return future
	}
	r.w.acknowledgementWait.Store(&wait)
	return r
}

func sendUnlessDone[T any](done <-chan struct{}, to chan<- T, value T) bool {
	select {
	case to <- value:
		return true
	case <-done:
		return false
	}
}

func (r *besideRig) request(t *testing.T, item contracts.Envelope) (<-chan error, <-chan *nats.Msg, requestExpiry) {
	t.Helper()
	answer := r.w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: time.Minute})
	expiry := testwait.Receive(t, "the expiry of the request of "+item.EventID+" to be armed", r.expiries)
	replies := testwait.Receive(t, "the request of "+item.EventID+" to begin its wait", r.begins)
	return answer, replies, expiry
}

func (r *besideRig) queueBeside(t *testing.T, item contracts.Envelope, held *testnats.Withheld, original func() bool, answerOriginal func()) {
	t.Helper()
	testwait.Receive(t, "the stream's acknowledgement of "+item.EventID+" to be held", held.Held())
	r.open.Store(false)
	hearPublishRefusal(r.w.conn, permissionsViolationOf(item.Topic))
	queued := testwait.Receive(t, "the wait of "+item.EventID+" beside its repeat for a definite answer to begin", r.selects)
	answerOriginal()
	testwait.Eventually(t, "the original's answer and the repeat's result for "+item.EventID+" to be queued", func() bool { return original() && queued() })
	r.release <- struct{}{}
}

func requestAcknowledgedBesideTheRepeat(t *testing.T) {
	r := startBesideRig(t)
	for round, item := range internalBatchOf("T-R11", "beside", besideRounds) {
		r.open.Store(true)
		held := r.proxy.WithholdPublishAck(Stream, uint64(round+1))
		answer, replies, _ := r.request(t, item)
		r.queueBeside(t, item, held, func() bool { return len(replies) > 0 }, held.Release)
		err := testwait.Receive(t, "the answer of the request of "+item.EventID, answer)
		r.flushes <- struct{}{}
		if err != nil {
			t.Fatalf("round %d: a window request that heard a refusal of its subject answered %v, want the original's answer, which was queued beside the repeat's result: the stream's acknowledgement", round, err)
		}
	}
}

func publishAcknowledgedBesideTheRepeat(t *testing.T) {
	r := startBesideRig(t)
	for round, item := range internalBatchOf("T-R11", "beside", besideRounds) {
		r.open.Store(true)
		held := r.proxy.WithholdPublishAck(Stream, uint64(round+1))
		answer := r.w.PublishAsync(item)
		future := testwait.Receive(t, "the publish of "+item.EventID+" to begin its wait", r.futures)
		r.queueBeside(t, item, held, func() bool { return len(future.Ok()) > 0 }, held.Release)
		if err := testwait.Receive(t, "the answer of the publish of "+item.EventID, answer); err != nil {
			t.Fatalf("round %d: a window publish that heard a refusal of its subject answered %v, want the original's answer, which was queued beside the repeat's result: the stream's acknowledgement", round, err)
		}
	}
}

func requestRefusedBesideTheRepeat(t *testing.T) {
	r := startBesideRig(t)
	items := internalBatchOf("T-R11", "beside", besideRounds)
	respond := make(chan struct{})
	if _, err := r.w.conn.Subscribe(items[0].Topic, func(msg *nats.Msg) {
		select {
		case <-respond:
		case <-r.done:
			return
		}
		_ = msg.RespondMsg(&nats.Msg{Header: nats.Header{"Status": []string{"503"}}})
	}); err != nil {
		t.Fatalf("subscribe %s: %v", items[0].Topic, err)
	}
	if err := r.w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", items[0].Topic, err)
	}
	for round, item := range items {
		r.open.Store(true)
		held := r.proxy.WithholdPublishAck(Stream, uint64(round+1))
		answer, replies, expiry := r.request(t, item)
		r.queueBeside(t, item, held, func() bool { return len(replies) > 0 }, func() { respond <- struct{}{} })
		r.flushes <- struct{}{}
		select {
		case <-expiry.settled:
		case err := <-answer:
			t.Fatalf("round %d: a window request that heard a refusal of its subject answered %v before its expiry, want the original's answer, which was queued beside the repeat's result: a no-responders reply, after which the request waits for its expiry", round, err)
		case <-testwait.Context(t).Done():
			t.Fatalf("round %d: the flush of the window request of %s never settled", round, item.EventID)
		}
		close(expiry.expire)
		err := testwait.Receive(t, "the answer of the request of "+item.EventID+" at its expiry", answer)
		held.Drop()
		if !errors.Is(err, ErrNotAcknowledged) || errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
			t.Fatalf("round %d: a window request that had a no-responders reply answered %v at its expiry, want ErrNotAcknowledged without ErrPublishUncertain or ErrPublishDenied", round, err)
		}
	}
}

func TestADefiniteWindowAcknowledgementIsTimedWhenItsAnswerIsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []heardSend{heardWindowRequest(), heardWindowPublish()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := clocktest.New(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC))
			w, proxy := pinnedThroughProxy(t, append(row.options(t), WithWindowClock(window))...)
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			ending, ended := make(chan struct{}, 1), make(chan struct{})
			releaseEnd := sync.OnceFunc(func() { close(ended) })
			t.Cleanup(releaseEnd)
			var once sync.Once
			endHeld := func(context.Context) {
				once.Do(func() {
					ending <- struct{}{}
					<-ended
				})
			}
			w.client.definiteEnd.Store(&endHeld)
			hear, answer := row.start(t, w, internalBatchItems()[0], time.Minute)
			testwait.Receive(t, "the stream's acknowledgement of "+row.name+" to be held", held.Held())
			held.Drop()
			hear()
			testwait.Receive(t, "the end of the call for a definite answer to be held", ending)
			read := window.Now()
			window.Advance(7 * time.Second)
			releaseEnd()
			if err := testwait.Receive(t, "the answer of "+row.name, answer); err != nil {
				t.Fatalf("%s that heard a refusal of its subject answered %v, want the definite answer's acknowledgement", row.name, err)
			}
			if got := w.AcknowledgedAt(answer); !got.Equal(read) {
				t.Fatalf("%s has the time %v, want %v, when the bus read the definite answer, not when the call for it ended", row.name, got, read)
			}
		})
	}
}

var definiteRepliesHeld sync.Map

var holdingDefiniteReplies = sync.OnceFunc(func() {
	drop := func(subject string) {
		if hold, ok := definiteRepliesHeld.Load(subject); ok {
			hold.(func())()
		}
	}
	definiteRepliesDrop.Store(&drop)
})

func holdDefiniteRepliesDrop(t *testing.T, subject string) (dropping <-chan struct{}, release func()) {
	holdingDefiniteReplies()
	reached, released := make(chan struct{}, 1), make(chan struct{})
	release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	definiteRepliesHeld.Store(subject, func() {
		select {
		case reached <- struct{}{}:
		default:
		}
		<-released
	})
	t.Cleanup(func() { definiteRepliesHeld.Delete(subject) })
	return reached, release
}

func TestADefiniteWindowAcknowledgementIsHandedOutBeforeItsReplySubscriptionEnds(t *testing.T) {
	t.Parallel()
	for i, row := range []heardSend{heardWindowRequest(), heardWindowPublish()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := internalBatchOf(fmt.Sprintf("T-R11-inbox-%d", i), "inbox", 1)[0]
			dropping, releaseDrop := holdDefiniteRepliesDrop(t, item.Topic)
			window := clocktest.New(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC))
			flushes := make(chan struct{})
			releaseFlush := sync.OnceFunc(func() { close(flushes) })
			t.Cleanup(releaseFlush)
			w, proxy := pinnedThroughProxy(t, WithWindowClock(window), WithBeforeRequestFlush(func() { <-flushes }))
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			budgets := make(chan time.Time, 1)
			dialIn := func(ctx context.Context) {
				budget, _ := ctx.Deadline()
				select {
				case budgets <- budget:
				default:
				}
			}
			w.client.definiteDialIn.Store(&dialIn)
			hear, answer := row.start(t, w, item, 2*time.Second)
			testwait.Receive(t, "the stream's acknowledgement of "+row.name+" to be held", held.Held())
			held.Drop()
			hear()
			releaseFlush()
			budget := testwait.Receive(t, "the repeat for a definite answer to begin its dial", budgets)
			testwait.Receive(t, "the end of the definite answer's reply subscription to be held", dropping)
			read := window.Now()
			window.Advance(7 * time.Second)
			testwait.Eventually(t, "the budget of the definite answer to end", func() bool { return time.Now().After(budget) })
			err, answered := testwait.Within(answer, heldAnswerGuard)
			releaseDrop()
			if !answered {
				t.Fatalf("%s that heard a refusal of its subject gave no answer within %s of the end of its definite answer's budget, want the definite answer's acknowledgement, which the bus read before the end of its reply subscription", row.name, heldAnswerGuard)
			}
			if err != nil {
				t.Fatalf("%s that heard a refusal of its subject answered %v, want the definite answer's acknowledgement, which the bus read before the end of its reply subscription", row.name, err)
			}
			if got := w.AcknowledgedAt(answer); !got.Equal(read) {
				t.Fatalf("%s has the time %v, want %v, when the bus read the definite answer, not when its reply subscription ended", row.name, got, read)
			}
		})
	}
}

var definiteInboxesHeld sync.Map

var holdingDefiniteInboxes = sync.OnceFunc(func() {
	read := func(subject string, replies *nats.Subscription) {
		if hold, ok := definiteInboxesHeld.Load(subject); ok {
			hold.(func(*nats.Subscription))(replies)
		}
	}
	definiteInboxRead.Store(&read)
})

func holdDefiniteInboxRead(t *testing.T, subject string) (reading <-chan *nats.Subscription, release func()) {
	holdingDefiniteInboxes()
	reached, released := make(chan *nats.Subscription, 1), make(chan struct{})
	release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	definiteInboxesHeld.Store(subject, func(replies *nats.Subscription) {
		select {
		case reached <- replies:
		default:
		}
		<-released
	})
	t.Cleanup(func() { definiteInboxesHeld.Delete(subject) })
	return reached, release
}

func TestADefiniteWindowAcknowledgementQueuedBeforeItsBudgetEndsIsKept(t *testing.T) {
	t.Parallel()
	for i, row := range []heardSend{heardWindowRequest(), heardWindowPublish()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := internalBatchOf(fmt.Sprintf("T-R12-read-%d", i), "read", 1)[0]
			reading, releaseRead := holdDefiniteInboxRead(t, item.Topic)
			window := clocktest.New(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC))
			flushes := make(chan struct{})
			releaseFlush := sync.OnceFunc(func() { close(flushes) })
			t.Cleanup(releaseFlush)
			w, proxy := pinnedThroughProxy(t, WithWindowClock(window), WithBeforeRequestFlush(func() { <-flushes }))
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			budgets := make(chan time.Time, 1)
			dialIn := func(ctx context.Context) {
				budget, _ := ctx.Deadline()
				select {
				case budgets <- budget:
				default:
				}
			}
			w.client.definiteDialIn.Store(&dialIn)
			hear, answer := row.start(t, w, item, 2*time.Second)
			testwait.Receive(t, "the stream's acknowledgement of "+row.name+" to be held", held.Held())
			held.Drop()
			hear()
			releaseFlush()
			budget := testwait.Receive(t, "the repeat for a definite answer to begin its dial", budgets)
			replies := testwait.Receive(t, "the definite answer's read of its isolated inbox to be held", reading)
			testwait.Eventually(t, "the definite answer's acknowledgement to be queued in its isolated inbox", func() bool {
				queued, _, err := replies.Pending()
				return err == nil && queued > 0
			})
			if queuedAt := time.Now(); !queuedAt.Before(budget) {
				t.Fatalf("control: the definite answer's acknowledgement was queued at %v, not before its budget ended at %v", queuedAt, budget)
			}
			window.Advance(7 * time.Second)
			read := window.Now()
			testwait.Eventually(t, "the budget of the definite answer to end while its read is held", func() bool { return time.Now().After(budget) })
			releaseRead()
			if err := testwait.Receive(t, "the answer of "+row.name, answer); err != nil {
				t.Fatalf("%s that heard a refusal of its subject answered %v, want the definite answer's acknowledgement, which was queued in its isolated inbox before its budget ended", row.name, err)
			}
			if got := w.AcknowledgedAt(answer); !got.Equal(read) {
				t.Fatalf("%s has the time %v, want %v, when the bus read the definite answer that was queued before its budget ended", row.name, got, read)
			}
		})
	}
}

func TestAStoredForwardKeepsTheAcknowledgementQueuedBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	t.Run("read after its deadline", func(t *testing.T) {
		t.Parallel()
		w, _ := pinnedThroughProxy(t)
		item := internalBatchOf("T-R11-late-wait", "late-wait", 1)[0]
		pending, err := w.client.StartRequestStoredTo(item.Topic, item, StoredMsgID(item), 3*time.Second, Keep{})
		if err != nil {
			t.Fatalf("control: the forward answered %v at its send, want it pending", err)
		}
		testwait.Eventually(t, "the stream's acknowledgement to reach the forward's inbox", func() bool {
			queued, _, err := pending.replies.Pending()
			return err == nil && queued > 0
		})
		if queuedAt := time.Now(); !queuedAt.Before(pending.deadline) {
			t.Fatalf("control: the stream's acknowledgement reached the forward's inbox at %v, not before its deadline %v", queuedAt, pending.deadline)
		}
		testwait.Eventually(t, "the forward's deadline to pass", func() bool { return time.Now().After(pending.deadline) })
		ack, err := pending.Wait()
		if err != nil || ack.Sequence != 1 {
			t.Fatalf("a stored forward whose acknowledgement reached its inbox before its deadline answered %+v, %v to a Wait after the deadline, want the acknowledgement in its inbox", ack, err)
		}
	})
	t.Run("read after its deadline while a write holds its connection", func(t *testing.T) {
		t.Parallel()
		w, _ := pinnedThroughProxy(t)
		item := internalBatchOf("T-R12-held-wait", "held-wait", 1)[0]
		pending, err := w.client.StartRequestStoredTo(item.Topic, item, StoredMsgID(item), 3*time.Second, Keep{})
		if err != nil {
			t.Fatalf("control: the forward answered %v at its send, want it pending", err)
		}
		testwait.Eventually(t, "the stream's acknowledgement to reach the forward's inbox", func() bool {
			queued, _, err := pending.replies.Pending()
			return err == nil && queued > 0
		})
		if queuedAt := time.Now(); !queuedAt.Before(pending.deadline) {
			t.Fatalf("control: the stream's acknowledgement reached the forward's inbox at %v, not before its deadline %v", queuedAt, pending.deadline)
		}
		conn := pending.watch.conn
		release := testnats.StartHandshakeHold(t, testnats.URL(t)).HoldWriteLockUnfrozen(t, conn)
		testwait.Eventually(t, "the forward's deadline to pass while a write holds its connection", func() bool { return time.Now().After(pending.deadline) })
		var ack StoredAck
		call := startHeldCall(func() error {
			var err error
			ack, err = pending.Wait()
			return err
		})
		err = answeredWhileHeld(t, conn, "a Wait after the deadline of a forward whose acknowledgement was queued before it", call)
		release()
		if err != nil || ack.Sequence != 1 {
			t.Fatalf("a stored forward whose acknowledgement reached its inbox before its deadline answered %+v, %v to a Wait after the deadline while a write held its connection, want the acknowledgement before the write let the connection go", ack, err)
		}
	})
}

// TestAStreamErrorToTheRepeatLeavesTheStoredWriteUncertain stores the first copy of a write under a
// message ID, drops the stream's acknowledgement of it, seals the stream and then hears a refusal of
// the write's subject. The repeat on a connection of its own gets the sealed stream's error, which
// answers for the repeat alone, so each write path answers uncertain and the stream holds the one copy.
func TestAStreamErrorToTheRepeatLeavesTheStoredWriteUncertain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		send heardSend
		also error
	}{
		{heardWindowRequest(), ErrNotAcknowledged},
		{heardWindowPublish(), ErrNotAcknowledged},
		{heardStoredForward(), ErrForwardNotStored},
	} {
		t.Run(row.send.name, func(t *testing.T) {
			t.Parallel()
			w, proxy := pinnedThroughProxy(t, row.send.options(t)...)
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			hear, answer := row.send.start(t, w, internalBatchItems()[0], publishAcknowledgementTimeout)
			testwait.Receive(t, "the stream's acknowledgement of "+row.send.name+" to be held", held.Held())
			held.Drop()
			direct := testnats.Connect(t, proxy.URL())
			changeServedStream(t, direct, func(config *jetstream.StreamConfig) { config.Sealed = true })
			hear()
			err := testwait.Receive(t, "the answer of "+row.send.name, answer)
			requireUncertainBesideTheSealedRepeat(t, row.send.name, err, row.also)
			requireTheOneStoredCopy(t, direct, row.send.name)
		})
	}
	t.Run("a stored publish", func(t *testing.T) {
		t.Parallel()
		client, hold := heldClient(t, WithReconnectWait(10*time.Millisecond))
		subject := contracts.AgentSubject(contracts.NoProject, "ses_sealed_repeat")
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		held := hold.Hold(subject)
		answered := make(chan error, 1)
		go func() {
			_, err := client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "sealed-repeat"}, "sealed-repeat")
			answered <- err
		}()
		testwait.Receive(t, "the hold to withhold the stored publish's acknowledgement", held.Withheld())
		direct := testnats.Connect(t, testnats.URL(t))
		changeServedStream(t, direct, func(config *jetstream.StreamConfig) { config.Sealed = true })
		hold.Release()
		hearPublishRefusal(client.Connection(), permissionsViolationOf(subject))
		err := testwait.Receive(t, "the answer of the stored publish", answered)
		requireUncertainBesideTheSealedRepeat(t, "a stored publish", err, ErrUnacknowledged)
		requireTheOneStoredCopy(t, direct, "a stored publish")
	})
}

func requireUncertainBesideTheSealedRepeat(t *testing.T, name string, err, also error) {
	t.Helper()
	if !errors.Is(err, ErrPublishUncertain) || !errors.Is(err, also) || errors.Is(err, ErrPublishDenied) {
		t.Fatalf("%s whose repeat the sealed stream refused answered %v, want ErrPublishUncertain and %v, and no ErrPublishDenied: the sealed stream's error answers for the repeat alone, and the stream holds the first copy", name, err, also)
	}
}

func requireTheOneStoredCopy(t *testing.T, conn *nats.Conn, name string) {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(Stream, nats.Context(testnats.Context(t)))
	if err != nil || info.State.Msgs != 1 {
		t.Fatalf("control: the stream after %s whose repeat it refused sealed is %+v, %v, want the one copy its first send stored", name, info, err)
	}
}
