package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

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

func answeredAtOnce(t *testing.T, what string, answer <-chan error) error {
	t.Helper()
	select {
	case err := <-answer:
		return err
	default:
		t.Fatalf("%s had no answer as its call returned", what)
		return nil
	}
}

// TestTheFenceIsAskedBeforeEverySend turns a window's fence refused between two of its sends. The
// send before the turn is stored. Each send asked after it, a single publish, a stored publish, a
// request and a batch, answers ErrReplyPathShut, and so does the batch's refusals as the window's,
// with nothing sent.
func TestTheFenceIsAskedBeforeEverySend(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	var open atomic.Bool
	open.Store(true)
	w := client.fencedWindowUntil(nil, open.Load)
	items := internalBatchItems()
	if err := testwait.Receive(t, "the send before the turn", w.PublishAsync(items[0].Item)); err != nil {
		t.Fatalf("the send before the fence turned = %v, want it stored", err)
	}
	open.Store(false)
	if refusals, window := w.BatchRefusals(items[1:4]); refusals != nil || !errors.Is(window, ErrReplyPathShut) {
		t.Fatalf("the batch's refusals after the turn = %v (the window's %v), want the window refused with %v once and no item's refusal", refusals, window, ErrReplyPathShut)
	}
	for _, send := range []struct {
		kind   string
		answer <-chan error
	}{
		{"a single publish", w.PublishAsync(items[4].Item)},
		{"a stored publish", w.PublishStoredAsync(items[5].Item.Topic, items[5].Item, StoredMsgID(items[5].Item))},
		{"a request", w.Request(items[6].Item.Topic, items[6].Item, RequestOptions{MsgID: StoredMsgID(items[6].Item)})},
	} {
		if err := testwait.Receive(t, send.kind+" after the turn", send.answer); !errors.Is(err, ErrReplyPathShut) {
			t.Fatalf("%s after the fence turned = %v, want %v", send.kind, err, ErrReplyPathShut)
		}
	}
	batch := w.PublishBatchAsync(t.Context(), items[7:10])
	if outcome := testwait.Receive(t, "the batch after the turn", batch.Outcome); !errors.Is(outcome.Err, ErrReplyPathShut) || outcome.Sent != 0 {
		t.Fatalf("the batch after the fence turned = %+v, want %v with nothing sent", outcome, ErrReplyPathShut)
	}
	for i, answer := range batch.Answers {
		if err := testwait.Receive(t, "a batch item's answer", answer); !errors.Is(err, ErrReplyPathShut) {
			t.Fatalf("item %d of the batch after the fence turned = %v, want %v", i, err, ErrReplyPathShut)
		}
	}
	if held := storedMessages(t, client); held != 1 {
		t.Fatalf("the stream holds %d messages, want only the send before the turn", held)
	}
}

// TestAStoppedWindowRefusesSendsAndStillProbes stops a window that has sent once. Every send asked
// of it after, a single publish, a stored publish, a request and a batch, answers
// ErrWindowStopped as its call returns, and so does the batch's refusals as the window's, with
// nothing sent. Its Probe still answers as the live connection does.
func TestAStoppedWindowRefusesSendsAndStillProbes(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	w := client.WindowUntil(nil)
	items := internalBatchItems()
	if err := testwait.Receive(t, "the send before the stop", w.PublishAsync(items[0].Item)); err != nil {
		t.Fatalf("the send before the stop = %v, want it stored", err)
	}
	w.Stop()
	if refusals, window := w.BatchRefusals(items[1:4]); refusals != nil || !errors.Is(window, ErrWindowStopped) {
		t.Fatalf("the batch's refusals after the stop = %v (the window's %v), want the window refused with %v once and no item's refusal", refusals, window, ErrWindowStopped)
	}
	for _, send := range []struct {
		kind   string
		answer <-chan error
	}{
		{"a single publish", w.PublishAsync(items[4].Item)},
		{"a stored publish", w.PublishStoredAsync(items[5].Item.Topic, items[5].Item, StoredMsgID(items[5].Item))},
		{"a request", w.Request(items[6].Item.Topic, items[6].Item, RequestOptions{MsgID: StoredMsgID(items[6].Item)})},
	} {
		if err := answeredAtOnce(t, send.kind+" after the stop", send.answer); !errors.Is(err, ErrWindowStopped) {
			t.Fatalf("%s after the stop = %v, want %v", send.kind, err, ErrWindowStopped)
		}
	}
	batch := w.PublishBatchAsync(t.Context(), items[7:10])
	for i, answer := range batch.Answers {
		if err := answeredAtOnce(t, "a batch item after the stop", answer); !errors.Is(err, ErrWindowStopped) {
			t.Fatalf("item %d of the batch after the stop = %v, want %v", i, err, ErrWindowStopped)
		}
	}
	if outcome := testwait.Receive(t, "the batch after the stop", batch.Outcome); !errors.Is(outcome.Err, ErrWindowStopped) || outcome.Sent != 0 {
		t.Fatalf("the batch after the stop = %+v, want %v with nothing sent", outcome, ErrWindowStopped)
	}
	if err := w.Probe(publishAcknowledgementTimeout); err != nil {
		t.Fatalf("the stopped window's probe of a live connection = %v, want nil", err)
	}
	if held := storedMessages(t, client); held != 1 {
		t.Fatalf("the stream holds %d messages, want only the send before the stop", held)
	}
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
