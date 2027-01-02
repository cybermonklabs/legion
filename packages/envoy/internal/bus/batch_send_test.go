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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unansweredFirst struct {
	js      jetstream.JetStream
	begin   chan struct{}
	begun   chan struct{}
	write   chan struct{}
	writing chan struct{}
	answer  chan struct{}
	written atomic.Bool
	batch   uint64

	mu     sync.Mutex
	closed bool
}

func holdFirstAnswer(t *testing.T, w *window) *unansweredFirst {
	t.Helper()
	p := &unansweredFirst{
		begin: make(chan struct{}), begun: make(chan struct{}),
		write: make(chan struct{}), writing: make(chan struct{}),
		answer: make(chan struct{}),
	}
	t.Cleanup(func() { close(p.answer) })
	w.newFastPublisher = func(js jetstream.JetStream, _ ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		p.js, p.batch = js, goroutinetest.ID()
		return p, nil
	}
	return p
}

func (p *unansweredFirst) AddMsg(*nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	close(p.begun)
	<-p.begin
	p.mu.Lock()
	p.js.Conn()
	close(p.writing)
	<-p.write
	p.written.Store(true)
	p.mu.Unlock()
	<-p.answer
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	return nil, errors.New("batch message 1 ack timeout")
}

func (p *unansweredFirst) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	return nil, jetstreamext.ErrBatchClosed
}

func (p *unansweredFirst) Close(context.Context) (*jetstreamext.BatchAck, error) {
	return nil, jetstreamext.ErrBatchClosed
}

func (p *unansweredFirst) IsClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func TestABatchsWaitForItsFirstAnswerEndsWithItsWindow(t *testing.T) {
	t.Parallel()
	start := time.Now()
	for _, row := range []struct {
		name  string
		cause error
		end   func(t *testing.T, w *window, lose func(), windows, acknowledgements *clocktest.Fake, renew func(time.Time), outcome <-chan BatchOutcome) BatchOutcome
	}{
		{"the stop", ErrWindowStopped, func(t *testing.T, w *window, _ func(), _, _ *clocktest.Fake, _ func(time.Time), outcome <-chan BatchOutcome) BatchOutcome {
			go w.Stop()
			return testwait.Receive(t, "the batch whose window stopped", outcome)
		}},
		{"the connection's loss", ErrUnavailable, func(t *testing.T, _ *window, lose func(), _, _ *clocktest.Fake, _ func(time.Time), outcome <-chan BatchOutcome) BatchOutcome {
			lose()
			return testwait.Receive(t, "the batch whose connection was lost", outcome)
		}},
		{"the window's deadline, once a renewal has moved it", ErrWindowDeadline, func(t *testing.T, _ *window, _ func(), windows, _ *clocktest.Fake, renew func(time.Time), outcome <-chan BatchOutcome) BatchOutcome {
			first := start.Add(time.Minute)
			windows.AwaitArmedAt(t, "the wait for the deadline", first)
			renewed := first.Add(time.Second)
			renew(renewed)
			windows.Set(first)
			return endsOnlyAt(t, windows, renewed, "the wait for the renewed deadline", outcome)
		}},
		{"the acknowledgement time", ErrNotAcknowledged, func(t *testing.T, _ *window, _ func(), _, acknowledgements *clocktest.Fake, _ func(time.Time), outcome <-chan BatchOutcome) BatchOutcome {
			return endsOnlyAt(t, acknowledgements, start.Add(publishAcknowledgementTimeout), "the wait for the first answer", outcome)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			windows, acknowledgements := clocktest.New(start), clocktest.New(start)
			w, proxy := pinnedThroughProxy(t, WithWindowClock(windows), WithPublishAcknowledgementClock(acknowledgements))
			var deadline atomic.Pointer[time.Time]
			renew := func(at time.Time) { deadline.Store(&at) }
			renew(start.Add(time.Minute))
			w.deadline = func() time.Time { return *deadline.Load() }
			publisher := holdFirstAnswer(t, w)
			close(publisher.begin)
			close(publisher.write)
			sends := w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:2]))
			testwait.Receive(t, "the batch's first message to be written", publisher.writing)
			outcome := row.end(t, w, func() { loseConnection(t, w, proxy) }, windows, acknowledgements, renew, sends.Outcome)
			if outcome.Sent != 1 || outcome.Stored != 0 || !errors.Is(outcome.Err, row.cause) {
				t.Fatalf("the batch ended by %s = %+v, want Sent 1, Stored 0 and %v", row.name, outcome, row.cause)
			}
			if first := answeredAtOnce(t, "the batch's first item", sends.Answers[0]); !errors.Is(first, row.cause) || errors.Is(first, ErrUnsent) {
				t.Errorf("the first item of the batch ended by %s answered %v, want %v without ErrUnsent", row.name, first, row.cause)
			}
			if second := answeredAtOnce(t, "the batch's second item", sends.Answers[1]); !errors.Is(second, row.cause) || !errors.Is(second, ErrUnsent) {
				t.Errorf("the second item of the batch ended by %s answered %v, want ErrUnsent wrapping %v", row.name, second, row.cause)
			}
		})
	}
}

func TestABatchGivenUpIsClosedOnceItsFirstAnswerComes(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	if _, err := w.batchGate(t.Context()); err != nil {
		t.Fatal(err)
	}
	items := internalBatchItems()[:3]
	before := w.conn.NumSubscriptions()
	held := proxy.Withhold(items[0].Topic, "")
	defer held.Release()
	sends := w.PublishBatchAsync(t.Context(), AsPublished(items))
	testwait.Receive(t, "the batch's first message held", held.Held())
	testwait.Returns(t, "the window's stop", w.Stop)
	if outcome := testwait.Receive(t, "the batch given up", sends.Outcome); outcome.Sent != 1 || !errors.Is(outcome.Err, ErrWindowStopped) {
		t.Fatalf("the batch given up = %+v, want Sent 1 and %v", outcome, ErrWindowStopped)
	}
	if open := w.conn.NumSubscriptions(); open != before+1 {
		t.Fatalf("control: the batch given up left %d subscriptions, want its own beside %d", open, before)
	}
	held.Release()
	testwait.Until(t, "the batch given up to end with its subscription", func() (int, bool) {
		open := w.conn.NumSubscriptions()
		return open, open == before
	})
	if !w.current() {
		t.Fatal("control: the window's connection was lost, which ends a batch by itself")
	}
}

func TestStopWaitsForABatchsFirstWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(p *unansweredFirst) (held <-chan struct{}, letGo func())
	}{
		{"before it asks for its connection", func(p *unansweredFirst) (<-chan struct{}, func()) {
			close(p.write)
			return p.begun, func() { close(p.begin) }
		}},
		{"in its write", func(p *unansweredFirst) (<-chan struct{}, func()) {
			close(p.begin)
			return p.writing, func() { close(p.write) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := fenceClient(t).WindowUntil(nil).(*window)
			publisher := holdFirstAnswer(t, w)
			held, letGo := row.hold(publisher)
			release := sync.OnceFunc(letGo)
			t.Cleanup(release)
			sends := w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:2]))
			testwait.Receive(t, "the batch's first message to be held "+row.name, held)
			stopped := make(chan bool, 1)
			go func() {
				w.Stop()
				stopped <- publisher.written.Load()
			}()
			testwait.UntilBeforeAnswer(t, "the batch to wait for its first write", "Stop", stopped, func() (string, bool) {
				trace, _ := goroutinetest.Trace(publisher.batch)
				return trace, strings.Contains(trace, "bus.(*batchSend).giveUp(")
			})
			release()
			if written := testwait.Receive(t, "Stop to return", stopped); !written {
				t.Fatal("Stop returned before the batch's first message was written")
			}
			if outcome := testwait.Receive(t, "the stopped batch", sends.Outcome); outcome.Sent != 1 || !errors.Is(outcome.Err, ErrWindowStopped) {
				t.Fatalf("the batch stopped %s = %+v, want Sent 1 and %v", row.name, outcome, ErrWindowStopped)
			}
		})
	}
}

func TestABatchsCloseEndsWithItsWindowsStop(t *testing.T) {
	t.Parallel()
	w := fenceClient(t).WindowUntil(nil).(*window)
	publisher := &heldClose{closing: make(chan struct{}), ended: make(chan error, 1)}
	w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return publisher, nil
	}
	w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:2]))
	testwait.Receive(t, "the close to wait for its answer", publisher.closing)
	w.Stop()
	if err := answeredAtOnce(t, "the close of the batch whose window stopped", publisher.ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the close of a batch whose window stopped ended with %v, want it cancelled at the stop", err)
	}
}

type answeredAsItGivesUp struct {
	js      jetstream.JetStream
	adding  chan uint64
	answer  chan struct{}
	giving  atomic.Bool
	reading chan struct{}
	read    chan struct{}

	mu     sync.Mutex
	closed bool
}

func (p *answeredAsItGivesUp) AddMsg(*nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	p.js.Conn()
	p.adding <- goroutinetest.ID()
	<-p.answer
	return &jetstreamext.FastPubAck{BatchSequence: 1, AckSequence: 1}, nil
}

func (p *answeredAsItGivesUp) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	return nil, jetstreamext.ErrBatchClosed
}

func (p *answeredAsItGivesUp) Close(context.Context) (*jetstreamext.BatchAck, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	return nil, jetstreamext.ErrBatchClosed
}

func (p *answeredAsItGivesUp) IsClosed() bool {
	if p.giving.CompareAndSwap(true, false) {
		p.reading <- struct{}{}
		<-p.read
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func TestABatchCountsItsFirstAcknowledgementQueuedAsItGivesUpItsWait(t *testing.T) {
	t.Parallel()
	start := time.Now()
	windows := clocktest.New(start)
	w, _ := pinnedThroughProxy(t, WithWindowClock(windows))
	due := start.Add(time.Minute)
	w.deadline = func() time.Time { return due }
	publisher := &answeredAsItGivesUp{adding: make(chan uint64, 1), answer: make(chan struct{}), reading: make(chan struct{}), read: make(chan struct{})}
	answerFirst, readOn := sync.OnceFunc(func() { close(publisher.answer) }), sync.OnceFunc(func() { close(publisher.read) })
	t.Cleanup(answerFirst)
	t.Cleanup(readOn)
	w.newFastPublisher = func(js jetstream.JetStream, _ ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		publisher.js = js
		return publisher, nil
	}
	sends := w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:2]))
	adding := testwait.Receive(t, "the batch's first message to be written", publisher.adding)
	windows.AwaitArmedAt(t, "the batch's wait for its first answer to watch its deadline", due)
	publisher.giving.Store(true)
	windows.Set(due)
	testwait.Receive(t, "the batch, past its deadline with no first answer, to read whether its publisher is closed", publisher.reading)
	answerFirst()
	testwait.Until(t, "the batch's first acknowledgement to be queued", func() (bool, bool) {
		live := goroutinetest.Live(adding)
		return live, !live
	})
	readOn()
	outcome := testwait.Receive(t, "the batch's outcome", sends.Outcome)
	if outcome.Sent != 1 || outcome.Stored != 1 || !errors.Is(outcome.Err, ErrWindowDeadline) {
		t.Fatalf("the batch whose first acknowledgement was queued as it gave up its wait = %+v, want Sent 1, Stored 1 and %v: that acknowledgement counts", outcome, ErrWindowDeadline)
	}
}
