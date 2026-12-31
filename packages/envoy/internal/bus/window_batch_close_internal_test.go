package bus

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type cutBeforeFirstCommit struct {
	jetstreamext.FastPublisher
	cut         func() (restore func())
	commits     int
	first       error
	firstClosed bool
}

func (p *cutBeforeFirstCommit) CommitMsg(ctx context.Context, msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.commits++
	if p.commits > 1 {
		return p.FastPublisher.CommitMsg(ctx, msg, opts...)
	}
	restore := p.cut()
	defer restore()
	ack, err := p.FastPublisher.CommitMsg(ctx, msg, opts...)
	p.first, p.firstClosed = err, p.FastPublisher.IsClosed()
	return ack, err
}

func TestAFastBatchCutAgainBeforeItsCloseLeavesNoSubscription(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	proxy := testnats.StartProxy(t, url)
	client, err := Connect([]string{proxy.URL()}, WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(w.conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Stream(testwait.Context(t), Stream); err != nil {
		t.Fatal(err)
	}
	publisher, err := jetstreamext.NewFastPublisher(js, jetstreamext.FastPublishFlowControl{AckTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	before := w.conn.NumSubscriptions()
	msg, err := messageOf(client, internalBatchItems()[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.AddMsg(msg); err != nil {
		t.Fatal(err)
	}
	if open := w.conn.NumSubscriptions(); open != before+1 {
		t.Fatalf("control: the batch's first message left %d subscriptions, want its acknowledgement subscription beside %d", open, before)
	}
	reconnecting := w.conn.StatusChanged(nats.RECONNECTING)
	t.Cleanup(func() { w.conn.RemoveStatusListener(reconnecting) })
	cut := func() {
		proxy.Cut()
		<-reconnecting
	}
	cut()
	ending := &cutBeforeFirstCommit{FastPublisher: publisher, cut: func() func() {
		cut()
		return proxy.Restore
	}}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.finishClose(ending, w.lifeEnded(), publishAcknowledgementTimeout)
	}()
	proxy.Restore()
	testwait.Receive(t, "the batch's end", ended)
	if !errors.Is(ending.first, nats.ErrReconnectBufExceeded) || ending.firstClosed {
		t.Fatalf("control: the ending cut again before its publish answered %v with the batch closed %t, want nats.go's refusal of the publish with the batch open", ending.first, ending.firstClosed)
	}
	if !publisher.IsClosed() || w.conn.NumSubscriptions() != before {
		t.Fatalf("after the second cut the batch is closed %t with %d subscriptions, want it closed with %d", publisher.IsClosed(), w.conn.NumSubscriptions(), before)
	}
}

type interruptedBatch struct {
	jetstreamext.FastPublisher
	interrupt func()
	atClose   bool
	added     int
	committed bool
}

func (p *interruptedBatch) publishFor(w *window) {
	w.newFastPublisher = func(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		fast, err := jetstreamext.NewFastPublisher(js, opts...)
		p.FastPublisher = fast
		return p, err
	}
}

func (p *interruptedBatch) AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	ack, err := p.FastPublisher.AddMsg(msg, opts...)
	p.added++
	if !p.atClose && p.added == 2 {
		p.interrupt()
	}
	return ack, err
}

func (p *interruptedBatch) CommitMsg(ctx context.Context, msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	if p.atClose && !p.committed {
		p.committed = true
		return nil, errors.New("ack timeout")
	}
	return p.FastPublisher.CommitMsg(ctx, msg, opts...)
}

func (p *interruptedBatch) Close(ctx context.Context) (*jetstreamext.BatchAck, error) {
	if p.atClose {
		p.interrupt()
	}
	return p.FastPublisher.Close(ctx)
}

func TestAStoppedWindowsFastBatchIsClosedOnItsLiveConnection(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.batchGate(t.Context()); err != nil {
		t.Fatal(err)
	}
	items := internalBatchItems()[:3]
	topic := items[0].Topic
	published := make(chan *nats.Msg, 16)
	if _, err := w.conn.ChanSubscribe(topic, published); err != nil {
		t.Fatal(err)
	}
	before := w.conn.NumSubscriptions()
	publisher := &interruptedBatch{interrupt: func() {
		w.answers.mu.Lock()
		defer w.answers.mu.Unlock()
		w.answers.stopped = true
	}}
	publisher.publishFor(w)
	outcome := testwait.Receive(t, "the batch whose window stopped", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	if !errors.Is(outcome.Err, ErrWindowStopped) || outcome.Sent != 2 {
		t.Fatalf("the batch whose window stopped = %+v, want %v with Sent 2", outcome, ErrWindowStopped)
	}
	testwait.Until(t, "the stopped batch to be closed with its subscription", func() (int, bool) {
		open := w.conn.NumSubscriptions()
		return open, publisher.IsClosed() && open == before
	})
	const after = "published after the close"
	if err := w.conn.Publish(topic, []byte(after)); err != nil {
		t.Fatal(err)
	}
	var closes []string
	for {
		msg := testwait.Receive(t, "the publish after the close", published)
		if string(msg.Data) == after {
			break
		}
		if len(msg.Data) == 0 {
			closes = append(closes, msg.Reply)
		}
	}
	if len(closes) != 1 || !strings.HasSuffix(closes[0], ".3.3.$FI") || !w.current() {
		t.Fatalf("the stopped batch sent empty messages with replies %q, its connection still current %t, want orbit.go's close alone, third of the batch, on the live connection", closes, w.current())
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

type interruptedMessage struct {
	jetstreamext.FastPublisher
	at        int
	atClose   bool
	interrupt func()
	stop      func()
	added     int
}

func (p *interruptedMessage) AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	p.added++
	if p.stop != nil && p.added == p.at {
		p.stop()
	}
	if !p.atClose && p.added == p.at {
		p.interrupt()
	}
	return p.FastPublisher.AddMsg(msg, opts...)
}

func (p *interruptedMessage) CommitMsg(ctx context.Context, msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.added++
	switch {
	case p.added != p.at:
	case p.atClose:
		return nil, errors.New("ack timeout")
	default:
		p.interrupt()
	}
	return p.FastPublisher.CommitMsg(ctx, msg, opts...)
}

func (p *interruptedMessage) Close(ctx context.Context) (*jetstreamext.BatchAck, error) {
	if p.atClose {
		p.interrupt()
	}
	return p.FastPublisher.Close(ctx)
}

func TestABatchMeetsNoServerBefore214WhenItsConnectionReturns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		at        int
		atClose   bool
		webSocket bool
		stopped   bool
		beside    bool
		want      error
	}{
		{name: "before its first message", at: 1, want: ErrUnavailable},
		{name: "before its second message", at: 2, want: ErrUnavailable},
		{name: "before its second message, on servers reached by WebSocket", at: 2, webSocket: true, want: ErrUnavailable},
		{name: "before its second message, once another batch of its connection ended", at: 2, beside: true, want: ErrUnavailable},
		{name: "before its commit", at: 3, want: ErrUnavailable},
		{name: "before its close", at: 3, atClose: true, want: ErrNotAcknowledged},
		{name: "before its close, after its window stopped and it ended", at: 2, atClose: true, stopped: true, want: ErrWindowStopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := func(version string) (url, dialled string) {
				server, url := testnats.StartConfig(t, `websocket { host: "127.0.0.1", port: -1, no_tls: true }`, []string{"-js"}, true, testnats.Announcing(version))
				if row.webSocket {
					return url, webSocketURL(t, server)
				}
				return url, url
			}
			url, dialled := start("")
			older, olderDialled := start("2.10.29")
			owner, err := ConnectOwningStream([]string{url})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			setStreamAllowsBatches(t, owner.Conn, true)
			items := internalBatchItems()[:3]
			observer := testnats.Connect(t, older)
			arrived := make(chan *nats.Msg, 16)
			if _, err := observer.ChanSubscribe(items[0].Topic, arrived); err != nil {
				t.Fatal(err)
			}
			if err := observer.Flush(); err != nil {
				t.Fatal(err)
			}

			proxy := testnats.StartProxy(t, dialled)
			var failed atomic.Int32
			client, err := Connect([]string{proxy.URL(), olderDialled}, WithReconnectWait(10*time.Millisecond), WithReconnectErrClock(func() time.Time {
				failed.Add(1)
				return time.Now()
			}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			conn, life := w.conn, w.lifeEnded()
			ended := make(chan struct{})
			publisher := &interruptedMessage{at: row.at, atClose: row.atClose, interrupt: func() {
				if row.beside {
					beside := testwait.Receive(t, "the other batch of the connection", client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(internalBatchOf("T-2", "beside", 2))).Outcome)
					if beside.Err != nil {
						t.Errorf("control: the other batch of the connection = %+v, want it stored", beside)
					}
				}
				if row.stopped {
					<-ended
				}
				proxy.Cut()
				<-life
				failed.Store(0)
				testwait.Until(t, "both servers refused, or the connection to return", func() (int32, bool) {
					attempts := failed.Load()
					return attempts, attempts >= 2 || conn.IsConnected()
				})
			}}
			if row.stopped {
				publisher.stop = func() {
					w.answers.mu.Lock()
					defer w.answers.mu.Unlock()
					w.answers.stopped = true
				}
			}
			w.newFastPublisher = func(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
				fast, err := jetstreamext.NewFastPublisher(js, opts...)
				publisher.FastPublisher = fast
				return publisher, err
			}
			outcome := testwait.Receive(t, "the batch whose connection was lost", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			close(ended)
			if !errors.Is(outcome.Err, row.want) {
				t.Fatalf("the batch cut %s = %+v, want %v", row.name, outcome, row.want)
			}
			testwait.Until(t, "the connection to come up on the older server", func() (string, bool) {
				url := conn.ConnectedUrl()
				return url, url == olderDialled
			})
			testwait.Until(t, "the batch to end", func() (bool, bool) {
				closed := publisher.IsClosed()
				return closed, closed
			})
			later := items[0]
			later.EventID, later.DedupeKey = "after-the-batch", "after-the-batch"
			client.WindowUntil(nil).PublishAsync(later)
			first := testwait.Receive(t, "the single publish to reach the older server", arrived)
			if !strings.Contains(string(first.Data), later.EventID) {
				t.Fatalf("the older server took a message of the batch, with reply %q, before the single publish", first.Reply)
			}
		})
	}
}

type refusedClose struct {
	fastPublisher
	refused atomic.Int32
}

func (p *refusedClose) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	return nil, errors.New("ack timeout")
}

func (p *refusedClose) Close(ctx context.Context) (*jetstreamext.BatchAck, error) {
	if p.refused.Add(1) <= 2 {
		return nil, errors.New("batch commit failed: i/o timeout")
	}
	return p.fastPublisher.Close(ctx)
}

func TestAFastBatchWhoseCloseIsRefusedOnItsLiveConnectionLeavesNoSubscription(t *testing.T) {
	t.Parallel()
	w := fenceClient(t).WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.batchGate(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := w.conn.NumSubscriptions()
	publisher := &refusedClose{}
	w.newFastPublisher = func(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		fast, err := newOrbitFastPublisher(js, opts...)
		publisher.fastPublisher = fast
		return publisher, err
	}
	outcome := testwait.Receive(t, "the batch whose commit drew no answer", w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:3])).Outcome)
	if !errors.Is(outcome.Err, ErrNotAcknowledged) || outcome.Sent != 3 {
		t.Fatalf("the batch whose commit drew no answer = %+v, want %v with Sent 3", outcome, ErrNotAcknowledged)
	}
	if refused := publisher.refused.Load(); refused < 1 {
		t.Fatal("control: the batch was never asked to close")
	}
	testwait.Until(t, "the batch to be closed with its subscription", func() (int, bool) {
		open := w.conn.NumSubscriptions()
		return open, publisher.IsClosed() && open == before
	})
	if !w.current() {
		t.Fatal("control: the window's connection was lost, which ends a batch by itself")
	}
}

type refusedCommits struct {
	fastPublisher
	refusals []error
	commits  chan struct{}
	closed   bool
}

func (p *refusedCommits) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.commits <- struct{}{}
	if len(p.refusals) == 0 {
		p.closed = true
		return nil, context.Canceled
	}
	refusal := p.refusals[0]
	p.refusals = p.refusals[1:]
	return nil, refusal
}

func (p *refusedCommits) IsClosed() bool { return p.closed }

func TestALostFastBatchsRefusedEndIsPacedWithinOneLife(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	w := testServerClient(t, WithClock(fake)).WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	refusals := []error{fmt.Errorf("batch commit failed: %w", nats.ErrConnectionDraining), errors.New("batch commit failed: broken pipe")}
	publisher := &refusedCommits{refusals: refusals, commits: make(chan struct{}, len(refusals)+1)}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.finishClose(publisher, endedLife, publishAcknowledgementTimeout)
	}()
	due := start
	for _, refusal := range refusals {
		testwait.Receive(t, fmt.Sprintf("the try that answers %v", refusal), publisher.commits)
		due = due.Add(reconnectRecheck)
		standJustBefore(t, fake, due, "the wait after a refused try")
		requireNothingYet(t, publisher.commits, "the next try")
		fake.Set(due)
	}
	testwait.Receive(t, "the try that ends the batch", publisher.commits)
	testwait.Receive(t, "the retries to stop once the batch is closed", ended)
	if !w.current() {
		t.Fatal("control: the window's connection was lost, so a later life could have brought the next try")
	}
}

type heldClose struct {
	stopHeldCommit
	closing chan struct{}
	ended   chan error
}

func (p *heldClose) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	return nil, errors.New("ack timeout")
}

func (p *heldClose) Close(ctx context.Context) (*jetstreamext.BatchAck, error) {
	close(p.closing)
	<-ctx.Done()
	p.closed = true
	p.ended <- ctx.Err()
	return nil, ctx.Err()
}

func TestAFastBatchsCloseEndsWithItsConnectionsLife(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	publisher := &heldClose{closing: make(chan struct{}), ended: make(chan error, 1)}
	w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return publisher, nil
	}
	w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:2]))
	testwait.Receive(t, "the close to wait for its answer", publisher.closing)
	loseConnection(t, w, proxy)
	if err := testwait.Receive(t, "the close to end", publisher.ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("a close whose connection was lost ended with %v, want it cancelled at the loss", err)
	}
}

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
