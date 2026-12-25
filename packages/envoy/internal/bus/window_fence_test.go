package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fenceClient(t *testing.T) *Client {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url})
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

func waitsInStop(id uint64) bool {
	trace, live := goroutinetest.Trace(id)
	header, _, _ := strings.Cut(trace, "\n")
	return live && strings.Contains(header, "[sync.WaitGroup.Wait") && strings.Contains(trace, "bus.(*answerBook).stop(")
}

// stopHeldCommit is a fast publisher whose second message's acknowledgement covers the first, and
// whose commit, once it has closed committing, waits for its context's end. Its close acknowledges
// the whole batch.
type stopHeldCommit struct {
	added      int
	committing chan struct{}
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
	return &jetstreamext.BatchAck{Stream: Stream, BatchSize: 3}, nil
}

func (p *stopHeldCommit) IsClosed() bool { return false }

// TestAStoppedBatchKeepsTheAnswersReadBeforeTheStop stops a window while its batch of three waits
// for its commit's answer, once the batch has read the second message's acknowledgement, which
// covers the first. When Stop returns, the first item answers nil, and the other two
// ErrWindowStopped, though the close after the stop acknowledges them. A real server's first
// flow-control answer covers nothing, and the next comes only after the flow's 100 messages, so the
// window's fast publisher is the test's (newFastPublisher), on a real server's pin and gate.
func TestAStoppedBatchKeepsTheAnswersReadBeforeTheStop(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	w := client.WindowUntil(nil).(*window)
	publisher := &stopHeldCommit{committing: make(chan struct{})}
	w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return publisher, nil
	}
	sends := w.PublishBatchAsync(t.Context(), internalBatchItems()[:3])
	testwait.Receive(t, "the batch's commit", publisher.committing)
	w.Stop()
	for i, want := range []error{nil, ErrWindowStopped, ErrWindowStopped} {
		if got := answeredAtOnce(t, "an item of the stopped batch", sends.Answers[i]); got != want {
			t.Fatalf("item %d of the batch stopped during its commit = %v, want %v", i, got, want)
		}
	}
	select {
	case outcome := <-sends.Outcome:
		if outcome.Stored != 1 || !errors.Is(outcome.Err, ErrWindowStopped) {
			t.Fatalf("the stopped batch's outcome = %+v, want the first item covered and %v", outcome, ErrWindowStopped)
		}
	default:
		t.Fatal("the stopped batch had no outcome when Stop returned")
	}
}
