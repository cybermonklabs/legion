package bus

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fenceClient(t *testing.T, options ...ConnectOption) *Client {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	return client
}

func storedMessages(t *testing.T, client *Client) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(Stream, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.Msgs
}

func answeredAtOnce(t testing.TB, what string, answer <-chan error) error {
	t.Helper()
	select {
	case err := <-answer:
		return err
	default:
		t.Fatalf("%s had no answer as its call returned", what)
		return nil
	}
}

// TestTheFenceIsAskedBeforeEverySend turns a window refused between two of its sends, by its fence
// or by its stop, which each send asks with the fence. The send before the turn is stored. Each send
// asked after it, a single publish, a stored publish, a request and a batch, answers the turn's
// refusal, ErrReplyPathShut or ErrWindowStopped, and so does the batch's refusals as the window's,
// with nothing sent. A single publish, a stored publish and a request answer it as their call
// returns, and so does a stopped window's batch. The window's Probe still answers as the live
// connection does.
func TestTheFenceIsAskedBeforeEverySend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		want        error
		open        func(*Client) (w Sender, turn func())
		batchAnswer func(t testing.TB, what string, answer <-chan error) error
	}{
		{"a fence that turns shut", ErrReplyPathShut, func(client *Client) (Sender, func()) {
			var open atomic.Bool
			open.Store(true)
			return client.fencedWindowUntil(nil, open.Load), func() { open.Store(false) }
		}, testwait.Receive[error]},
		{"a window that stops", ErrWindowStopped, func(client *Client) (Sender, func()) {
			w := client.WindowUntil(nil)
			return w, w.Stop
		}, answeredAtOnce},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := fenceClient(t)
			w, turn := row.open(client)
			items := internalBatchItems()
			if err := testwait.Receive(t, "the send before the turn", w.PublishAsync(items[0].Item)); err != nil {
				t.Fatalf("the send before the turn = %v, want it stored", err)
			}
			turn()
			if refusals, window := w.BatchRefusals(items[1:4]); refusals != nil || !errors.Is(window, row.want) {
				t.Fatalf("the batch's refusals after the turn = %v (the window's %v), want the window refused with %v once and no item's refusal", refusals, window, row.want)
			}
			for _, send := range []struct {
				kind   string
				answer <-chan error
			}{
				{"a single publish", w.PublishAsync(items[4].Item)},
				{"a stored publish", w.PublishStoredAsync(items[5].Item.Topic, items[5].Item, StoredMsgID(items[5].Item))},
				{"a request", w.Request(items[6].Item.Topic, items[6].Item, RequestOptions{MsgID: StoredMsgID(items[6].Item)})},
			} {
				if err := answeredAtOnce(t, send.kind+" after the turn", send.answer); !errors.Is(err, row.want) {
					t.Fatalf("%s after the turn = %v, want %v", send.kind, err, row.want)
				}
			}
			batch := w.PublishBatchAsync(t.Context(), items[7:10])
			for i, answer := range batch.Answers {
				if err := row.batchAnswer(t, "a batch item after the turn", answer); !errors.Is(err, row.want) {
					t.Fatalf("item %d of the batch after the turn = %v, want %v", i, err, row.want)
				}
			}
			if outcome := testwait.Receive(t, "the batch after the turn", batch.Outcome); !errors.Is(outcome.Err, row.want) || outcome.Sent != 0 {
				t.Fatalf("the batch after the turn = %+v, want %v with nothing sent", outcome, row.want)
			}
			if err := w.Probe(publishAcknowledgementTimeout); err != nil {
				t.Fatalf("the refused window's probe of a live connection = %v, want nil", err)
			}
			if held := storedMessages(t, client); held != 1 {
				t.Fatalf("the stream holds %d messages, want only the send before the turn", held)
			}
		})
	}
}

// TestStopWaitsForASendPastItsStopCheck holds a window's single publish at its fence, after the
// send's stop check and before its write, and stops the window meanwhile. Stop does not return while
// the send is held. Once the send goes on, it writes and Stop returns: the stream stores the send,
// whose answer is ErrWindowStopped, since it had none at the stop.
func TestStopWaitsForASendPastItsStopCheck(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	asked, release := make(chan struct{}), make(chan struct{})
	letSend := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letSend)
	w := client.fencedWindowUntil(nil, func() bool {
		close(asked)
		<-release
		return true
	})
	sent := make(chan (<-chan error), 1)
	go func() { sent <- w.PublishAsync(internalBatchItems()[0].Item) }()
	testwait.Receive(t, "the send to ask its fence, past its stop check", asked)

	ids := make(chan uint64, 1)
	stopped := make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		w.Stop()
		close(stopped)
	}()
	id := testwait.Receive(t, "the id of the goroutine stopping the window", ids)
	returned := testwait.Until(t, "Stop to wait for the held send, or to return", func() (bool, bool) {
		select {
		case <-stopped:
			return true, true
		default:
		}
		return false, waitsInStop(id)
	})
	if returned {
		t.Fatal("Stop returned while a send past its stop check was held before its write, want it to wait for the write")
	}
	letSend()
	testwait.Receive(t, "Stop to return once the held send wrote", stopped)
	answer := testwait.Receive(t, "the held send's call to return", sent)
	if err := testwait.Receive(t, "the held send's answer", answer); !errors.Is(err, ErrWindowStopped) {
		t.Fatalf("the send written during Stop answered %v, want %v", err, ErrWindowStopped)
	}
	testwait.Until(t, "the stream to store the send written before Stop returned", func() (uint64, bool) {
		held := storedMessages(t, client)
		return held, held == 1
	})
}

// TestASendHeldAtItsFencePastTheDeadlineWritesNothing holds a window's single publish, or its
// request, at its fence, after the send's own checks of the window's deadline, and moves the
// window's clock to the deadline before letting the send go. The send answers ErrWindowDeadline,
// and the stream holds nothing of it.
func TestASendHeldAtItsFencePastTheDeadlineWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind string
		send func(w Sender, item contracts.Envelope) <-chan error
	}{
		{"a single publish", func(w Sender, item contracts.Envelope) <-chan error { return w.PublishAsync(item) }},
		{"a request", func(w Sender, item contracts.Envelope) <-chan error {
			return w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item)})
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			windowClock := clocktest.New(time.Now())
			client := fenceClient(t, WithWindowClock(windowClock))
			deadline := windowClock.Now().Add(time.Minute)
			asked, release := make(chan struct{}), make(chan struct{})
			letSend := sync.OnceFunc(func() { close(release) })
			t.Cleanup(letSend)
			w := client.fencedWindowUntil(func() time.Time { return deadline }, func() bool {
				close(asked)
				<-release
				return true
			})
			sent := make(chan (<-chan error), 1)
			go func() { sent <- row.send(w, internalBatchItems()[0].Item) }()
			testwait.Receive(t, "the send to ask its fence, past its deadline checks", asked)
			windowClock.Advance(time.Minute)
			letSend()
			answer := testwait.Receive(t, "the held send's call to return", sent)
			if err := testwait.Receive(t, "the held send's answer", answer); !errors.Is(err, ErrWindowDeadline) {
				t.Fatalf("%s let go at its window's deadline answered %v, want %v", row.kind, err, ErrWindowDeadline)
			}
			if held := storedMessages(t, client); held != 0 {
				t.Fatalf("the stream holds %d messages, want none of the send let go at its window's deadline", held)
			}
		})
	}
}

func waitsInStop(id uint64) bool {
	trace, live := goroutinetest.Trace(id)
	header, _, _ := strings.Cut(trace, "\n")
	return live && strings.Contains(header, "[sync.WaitGroup.Wait") && strings.Contains(trace, "bus.(*answerBook).stop(")
}

// stopHeldCommit is a fast publisher whose second message's acknowledgement covers the first, and
// whose commit, once it has closed committing, waits for its context's end. Its close acknowledges
// three messages.
type stopHeldCommit struct {
	added      int
	committing chan struct{}
	closed     bool
}

func (p *stopHeldCommit) AddMsg(*nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	p.added++
	return &jetstreamext.FastPubAck{BatchSequence: uint64(p.added), AckSequence: uint64(p.added - 1)}, nil
}

func (p *stopHeldCommit) CommitMsg(ctx context.Context, _ *nats.Msg, _ ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	close(p.committing)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *stopHeldCommit) Close(context.Context) (*jetstreamext.BatchAck, error) {
	p.closed = true
	return &jetstreamext.BatchAck{Stream: Stream, BatchSize: 3}, nil
}

func (p *stopHeldCommit) IsClosed() bool { return p.closed }

type stopHeldAdd struct {
	stopHeldCommit
	held    int
	adding  chan struct{}
	release chan struct{}
}

func (p *stopHeldAdd) AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	if p.added+1 == p.held {
		close(p.adding)
		<-p.release
	}
	return p.stopHeldCommit.AddMsg(msg, opts...)
}

type failedCommit struct {
	stopHeldCommit
	commit    error
	committed bool
	closing   chan struct{}
	release   chan struct{}
}

func (p *failedCommit) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.committed = true
	return nil, p.commit
}

func (p *failedCommit) IsClosed() bool {
	if !p.committed {
		return false
	}
	if p.closing != nil {
		close(p.closing)
		p.closing = nil
		<-p.release
	}
	return true
}

type itemAnswer struct {
	want  string
	holds func(error) bool
}

var (
	coveredItem   = itemAnswer{"nil", func(err error) bool { return err == nil }}
	handedOffItem = itemAnswer{"ErrWindowStopped and not ErrUnsent", func(err error) bool {
		return errors.Is(err, ErrWindowStopped) && !errors.Is(err, ErrUnsent) && !errors.Is(err, ErrBatchStopped)
	}}
	unsentItem = itemAnswer{"ErrUnsent wrapping ErrWindowStopped", func(err error) bool {
		return errors.Is(err, ErrUnsent) && errors.Is(err, ErrWindowStopped) && !errors.Is(err, ErrBatchStopped)
	}}
)

// TestAStoppedBatchAnswersEachItemByWhetherItWasSent stops a window while its batch of four is
// held: at its fence before its first hand-off, at its third hand-off, at its commit, or at its
// first hand-off while its deadline passes or its connection is lost after the stop. In the last
// row its commit answered orbit.go's acknowledgement timeout before the stop, and the batch is held
// as it asks whether its publisher closed, once it has that outcome. Each message's
// acknowledgement covers the messages before it. A real server's first flow-control answer covers
// nothing, and the next comes only after the flow's 100 messages, so the window's fast publisher
// is the test's (newFastPublisher), on a real server's pin and gate. When Stop returns, the batch
// has its outcome, Sent counting its hand-offs and Stored only what the answers read before the
// end of its sends covered, not the close's acknowledgement after the stop; its Err is the stop
// wherever the batch read it before the late cause, and the timeout it read before the stop. Every
// item has its answer, which no late cause decides: nil where the stream's answers covered it
// before the stop; ErrWindowStopped where it was handed off and not covered before the stop, the
// second item, which the third message's acknowledgement covers after the stop, included; and
// ErrUnsent wrapping ErrWindowStopped where it was never handed off. No item answers
// ErrBatchStopped.
func TestAStoppedBatchAnswersEachItemByWhetherItWasSent(t *testing.T) {
	t.Parallel()
	fenced := func(t *testing.T, fence func() bool) (*window, func()) {
		return fenceClient(t).fencedWindowUntil(nil, fence).(*window), func() {}
	}
	for _, row := range []struct {
		name     string
		open     func(t *testing.T, fence func() bool) (w *window, late func())
		fence    bool
		held     int
		timesOut bool
		sent     int
		stored   int
		outcome  error
		want     []itemAnswer
	}{
		{name: "at its fence", open: fenced, fence: true, outcome: ErrWindowStopped,
			want: []itemAnswer{unsentItem, unsentItem, unsentItem, unsentItem}},
		{name: "at its third hand-off", open: fenced, held: 3, sent: 3, stored: 2, outcome: ErrWindowStopped,
			want: []itemAnswer{coveredItem, handedOffItem, handedOffItem, unsentItem}},
		{name: "at its commit", open: fenced, sent: 4, stored: 2, outcome: ErrWindowStopped,
			want: []itemAnswer{coveredItem, coveredItem, handedOffItem, handedOffItem}},
		{name: "at its first hand-off, its deadline passing after the stop", open: func(t *testing.T, _ func() bool) (*window, func()) {
			windowClock := clocktest.New(time.Now())
			deadline := windowClock.Now().Add(time.Minute)
			w := fenceClient(t, WithWindowClock(windowClock)).WindowUntil(func() time.Time { return deadline }).(*window)
			return w, func() { windowClock.Advance(time.Minute) }
		}, held: 1, sent: 1, outcome: ErrWindowStopped,
			want: []itemAnswer{handedOffItem, unsentItem, unsentItem, unsentItem}},
		{name: "at its first hand-off, its connection lost after the stop", open: func(t *testing.T, _ func() bool) (*window, func()) {
			w, proxy := pinnedThroughProxy(t)
			return w, func() { loseConnection(t, w, proxy) }
		}, held: 1, sent: 1, outcome: ErrWindowStopped,
			want: []itemAnswer{handedOffItem, unsentItem, unsentItem, unsentItem}},
		{name: "at its close, its commit's acknowledgement timeout read before the stop", open: fenced, timesOut: true, sent: 4, stored: 2, outcome: ErrNotAcknowledged,
			want: []itemAnswer{coveredItem, coveredItem, handedOffItem, handedOffItem}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			adding, release := make(chan struct{}), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			t.Cleanup(letGo)
			committing := make(chan struct{})
			var publisher fastPublisher = &stopHeldAdd{stopHeldCommit: stopHeldCommit{committing: committing}, held: row.held, adding: adding, release: release}
			held := committing
			var fence func() bool
			switch {
			case row.fence:
				asked := make(chan struct{})
				held = asked
				fence = func() bool {
					close(asked)
					<-release
					return true
				}
			case row.held != 0:
				held = adding
			case row.timesOut:
				closing := make(chan struct{})
				held = closing
				publisher = &failedCommit{commit: errors.New("ack timeout"), closing: closing, release: release}
			}
			w, late := row.open(t, fence)
			w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
				return publisher, nil
			}
			sends := w.PublishBatchAsync(t.Context(), internalBatchItems()[:4])
			testwait.Receive(t, "the batch to be held "+row.name, held)
			stopped := make(chan struct{})
			go func() {
				w.Stop()
				close(stopped)
			}()
			testwait.Until(t, "the window's stop to be marked", func() (bool, bool) {
				marked := w.answers.isStopped()
				return marked, marked
			})
			late()
			letGo()
			testwait.Receive(t, "Stop to return", stopped)
			for i, want := range row.want {
				if got := answeredAtOnce(t, "an item of the stopped batch", sends.Answers[i]); !want.holds(got) {
					t.Fatalf("item %d of the batch stopped %s answered %v, want %s", i, row.name, got, want.want)
				}
			}
			select {
			case outcome := <-sends.Outcome:
				if outcome.Sent != row.sent || outcome.Stored != row.stored || !errors.Is(outcome.Err, row.outcome) {
					t.Fatalf("the batch stopped %s = %+v, want Sent %d, Stored %d and %v", row.name, outcome, row.sent, row.stored, row.outcome)
				}
			default:
				t.Fatalf("the batch stopped %s had no outcome when Stop returned", row.name)
			}
		})
	}
}

// TestASendTheWindowRefusesBeforeItsWriteAnswersErrUnsent asks a window that refuses sends, by its
// stop, its deadline, its fence or the loss of the connection it pinned, for a single publish, a
// stored publish, a request and a batch's refusals. Each send answers, as its call returns,
// ErrUnsent wrapping the window's refusal, and the batch's refusals answer it once as the window's,
// with no item's.
func TestASendTheWindowRefusesBeforeItsWriteAnswersErrUnsent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		cause error
		open  func(t *testing.T) Sender
	}{
		{"its stop", ErrWindowStopped, func(t *testing.T) Sender {
			w := fenceClient(t).WindowUntil(nil)
			w.Stop()
			return w
		}},
		{"its deadline", ErrWindowDeadline, func(t *testing.T) Sender {
			deadline := time.Now()
			return fenceClient(t).WindowUntil(func() time.Time { return deadline })
		}},
		{"its fence", ErrReplyPathShut, func(t *testing.T) Sender {
			return fenceClient(t).fencedWindowUntil(nil, func() bool { return false })
		}},
		{"the loss of the connection it pinned", ErrUnavailable, func(t *testing.T) Sender {
			w, proxy := pinnedThroughProxy(t)
			loseConnection(t, w, proxy)
			return w
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.open(t)
			items := internalBatchItems()
			for _, send := range []struct {
				kind   string
				answer <-chan error
			}{
				{"a single publish", w.PublishAsync(items[0].Item)},
				{"a stored publish", w.PublishStoredAsync(items[1].Item.Topic, items[1].Item, StoredMsgID(items[1].Item))},
				{"a request", w.Request(items[2].Item.Topic, items[2].Item, RequestOptions{MsgID: StoredMsgID(items[2].Item)})},
			} {
				if err := answeredAtOnce(t, send.kind, send.answer); !errors.Is(err, ErrUnsent) || !errors.Is(err, row.cause) {
					t.Fatalf("%s of a window refused by %s answered %v, want ErrUnsent wrapping %v", send.kind, row.name, err, row.cause)
				}
			}
			if refusals, window := w.BatchRefusals(items[3:6]); refusals != nil || !errors.Is(window, ErrUnsent) || !errors.Is(window, row.cause) {
				t.Fatalf("the batch's refusals of a window refused by %s = %v (the window's %v), want the window's ErrUnsent wrapping %v and no item's", row.name, refusals, window, row.cause)
			}
		})
	}
}

// TestASendToAServerThatTakesNoHeadersAnswersErrUnsent sends a single publish, a stored publish and
// a request on a window pinned to a server that takes no headers. Every message of a window carries
// headers, so nats.go refuses each before it takes the message, and each answers, as its call
// returns, ErrUnsent wrapping nats.go's refusal.
func TestASendToAServerThatTakesNoHeadersAnswersErrUnsent(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "no_header_support: true\njetstream {}\n", []string{"-js"}, true)
	client, err := Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil)
	items := internalBatchItems()
	for _, send := range []struct {
		kind   string
		answer <-chan error
	}{
		{"a single publish", w.PublishAsync(items[0].Item)},
		{"a stored publish", w.PublishStoredAsync(items[1].Item.Topic, items[1].Item, StoredMsgID(items[1].Item))},
		{"a request", w.Request(items[2].Item.Topic, items[2].Item, RequestOptions{MsgID: StoredMsgID(items[2].Item)})},
	} {
		if err := answeredAtOnce(t, send.kind, send.answer); !errors.Is(err, ErrUnsent) || !errors.Is(err, nats.ErrHeadersNotSupported) {
			t.Fatalf("%s to a server that takes no headers answered %v, want ErrUnsent wrapping %v", send.kind, err, nats.ErrHeadersNotSupported)
		}
	}
}

func TestARefusalTheStopOvertakesAnswersTheStop(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	for _, row := range []struct {
		name string
		late error
		open func() *window
	}{
		{"its fence", ErrReplyPathShut, func() *window {
			return client.fencedWindowUntil(nil, func() bool { return false }).(*window)
		}},
		{"its deadline", ErrWindowDeadline, func() *window {
			deadline := time.Now()
			return client.WindowUntil(func() time.Time { return deadline }).(*window)
		}},
	} {
		for _, kind := range []struct {
			name string
			send func(w *window, item contracts.Envelope) <-chan error
		}{
			{"a single publish", func(w *window, item contracts.Envelope) <-chan error { return w.PublishAsync(item) }},
			{"a request", func(w *window, item contracts.Envelope) <-chan error {
				return w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item)})
			}},
		} {
			t.Run(kind.name+" refused by "+row.name, func(t *testing.T) {
				for _, afterCheck := range []bool{false, true} {
					when := "before the final stopped check"
					if afterCheck {
						when = "after the final stopped check, before enqueue"
					}
					t.Run(when, func(t *testing.T) {
						w := row.open()
						stopped := make(chan struct{})
						stopOvertook := false
						stop := func() {
							ids := make(chan uint64, 1)
							go func() {
								ids <- goroutinetest.ID()
								w.Stop()
								close(stopped)
							}()
							id := testwait.Receive(t, "the id of the goroutine stopping the refused send", ids)
							stopOvertook = testwait.Until(t, "Stop to finish or wait for the refusal's enqueue", func() (bool, bool) {
								select {
								case <-stopped:
									return true, true
								default:
								}
								trace, live := goroutinetest.Trace(id)
								header, _, _ := strings.Cut(trace, "\n")
								return false, live && strings.Contains(header, "[sync.Mutex.Lock") && strings.Contains(trace, "bus.(*answerBook).stop(")
							})
						}
						if afterCheck {
							w.beforeRefusalEnqueue.Store(&stop)
						} else {
							w.beforeRefusal.Store(&stop)
						}
						answer := kind.send(w, internalBatchItems()[0].Item)
						testwait.Receive(t, "Stop to finish before reading the refusal's answer", stopped)
						err := answeredAtOnce(t, kind.name, answer)
						want, absent := row.late, ErrWindowStopped
						if stopOvertook {
							want, absent = ErrWindowStopped, row.late
						}
						if !errors.Is(err, ErrUnsent) || !errors.Is(err, want) || errors.Is(err, absent) {
							t.Fatalf("%s refused by %s, with Stop returning before its enqueue %t, answered %v, want ErrUnsent wrapping %v and not %v", kind.name, row.name, stopOvertook, err, want, absent)
						}
					})
				}
			})
		}
	}
}

// TestARequestLostAfterItsWriteIsNotUnsent sends a request through a proxy that withholds the
// stream's acknowledgement of it, then cuts the connection. The request answers ErrUnavailable
// without ErrUnsent: it was written, so the stream may hold it.
func TestARequestLostAfterItsWriteIsNotUnsent(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	item := internalBatchItems()[0].Item
	held := proxy.WithholdPublishAck(Stream, 1)
	defer held.Release()
	answer := w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item)})
	testwait.Receive(t, "the stream's acknowledgement of the request to be held", held.Held())
	proxy.Cut()
	if err := testwait.Receive(t, "the answer of the request lost after its write", answer); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUnsent) {
		t.Fatalf("a request whose connection was lost after its write answered %v, want ErrUnavailable without ErrUnsent", err)
	}
}

// TestASendWhoseWriteFailedIsNotUnsent pins a window, on a client whose writes have a deadline,
// through a proxy that then stops reading, and sends one message far larger than the client's
// socket and the proxy can take: a single publish, a request, or the first message of a fast
// batch. nats.go writes the message as it takes it, and that write fails at its deadline, once
// part of the message can have gone. The send was handed to NATS: it answers ErrUnavailable
// without ErrUnsent, and the batch counts its first message handed off and answers its second,
// which it never handed off, ErrUnsent.
func TestASendWhoseWriteFailedIsNotUnsent(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	for _, row := range []struct {
		name string
		send func(t *testing.T, w *window, items []BatchItem) error
	}{
		{"a single publish", func(t *testing.T, w *window, items []BatchItem) error {
			return testwait.Receive(t, "the single publish's answer", w.PublishAsync(items[0].Item))
		}},
		{"a request", func(t *testing.T, w *window, items []BatchItem) error {
			return testwait.Receive(t, "the request's answer", w.Request(items[0].Item.Topic, items[0].Item, RequestOptions{MsgID: StoredMsgID(items[0].Item)}))
		}},
		{"the first message of a fast batch", func(t *testing.T, w *window, items []BatchItem) error {
			sends := w.PublishBatchAsync(t.Context(), items[:2])
			outcome := testwait.Receive(t, "the batch's outcome", sends.Outcome)
			if outcome.Sent != 1 {
				t.Fatalf("the batch whose first message's write failed = %+v, want that message counted handed off", outcome)
			}
			if err := answeredAtOnce(t, "the batch's second item", sends.Answers[1]); !errors.Is(err, ErrUnsent) {
				t.Fatalf("the batch's second item, never handed off, answered %v, want ErrUnsent", err)
			}
			return answeredAtOnce(t, "the batch's first item", sends.Answers[0])
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, url, testnats.ProxySmallClientWindow())
			client, err := Connect([]string{proxy.URL()}, WithWriteDeadline(300*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(proxy.Restore)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			if _, err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
				t.Fatal(err)
			}
			smallSendBuffer(t, client)
			proxy.Freeze()
			items := internalBatchItems()
			items[0].Item.Payload = strings.Repeat("p", 900<<10)
			if err := row.send(t, w, items); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUnsent) {
				t.Fatalf("%s whose write failed answered %v, want ErrUnavailable without ErrUnsent", row.name, err)
			}
		})
	}
}

func smallSendBuffer(t *testing.T, client *Client) {
	t.Helper()
	dialer, ok := client.Connection().Opts.CustomDialer.(*severableDialer)
	if !ok {
		t.Fatal("the client's connection was not dialled by the bus")
	}
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	for _, ref := range dialer.open {
		if conn := ref.Value(); conn != nil {
			if err := conn.socket.(*net.TCPConn).SetWriteBuffer(8 << 10); err != nil {
				t.Fatalf("shrink the client's send buffer: %v", err)
			}
		}
	}
}

type markOnFirstAdd struct {
	mark      func()
	added     int
	committed bool
	closed    bool
}

func (p *markOnFirstAdd) AddMsg(*nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	p.added++
	if p.added == 1 {
		p.mark()
	}
	return &jetstreamext.FastPubAck{BatchSequence: uint64(p.added), AckSequence: uint64(p.added)}, nil
}

func (p *markOnFirstAdd) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.committed = true
	return &jetstreamext.BatchAck{Stream: Stream, BatchSize: uint64(p.added + 1)}, nil
}

func (p *markOnFirstAdd) Close(context.Context) (*jetstreamext.BatchAck, error) {
	p.closed = true
	return nil, jetstreamext.ErrBatchClosed
}

func (p *markOnFirstAdd) IsClosed() bool { return p.closed }

// TestABatchHandsOffNothingOnceItsWindowsStopIsMarked marks a window's stop as the window's batch
// adds its first message, as Stop marks its book before its end of the batch's context lands on a
// goroutine of its own. The batch hands off nothing after the mark: its outcome is
// ErrWindowStopped with only the first message sent, and it never commits.
func TestABatchHandsOffNothingOnceItsWindowsStopIsMarked(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	w := client.WindowUntil(nil).(*window)
	publisher := &markOnFirstAdd{mark: func() {
		w.answers.mu.Lock()
		defer w.answers.mu.Unlock()
		w.answers.stopped = true
	}}
	w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return publisher, nil
	}
	outcome := testwait.Receive(t, "the batch whose window's stop was marked", w.PublishBatchAsync(t.Context(), internalBatchItems()[:4]).Outcome)
	if publisher.added != 1 || publisher.committed {
		t.Fatalf("the batch added %d messages and committed %t once its window's stop was marked at its first, want only the first added", publisher.added, publisher.committed)
	}
	if outcome.Sent != 1 || !errors.Is(outcome.Err, ErrWindowStopped) {
		t.Fatalf("the batch whose window's stop was marked = %+v, want Sent 1 and %v", outcome, ErrWindowStopped)
	}
}
