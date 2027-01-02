//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoredForwardWhoseFlushTimedOutKeepsTheAcknowledgementQueuedBeforeIt(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	hold := testnats.StartReplyHold(t, url)
	flushes := clocktest.New(time.Now())
	client, err := Connect([]string{hold.URL()}, WithWindowClock(flushes), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	const marked = "forward-flush-timeout.mark"
	marks, err := conn.SubscribeSync(marked)
	if err != nil {
		t.Fatalf("subscribe %s: %v", marked, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", marked, err)
	}
	marker := testnats.Connect(t, url)
	item := internalBatchOf("T-R13-flush-timeout", "flush-timeout", 1)[0]
	flush := hold.HoldFlush(item.Topic)
	acknowledged := hold.WatchReply(item.Topic)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	type start struct {
		pending *PendingForward
		err     error
	}
	starts := make(chan start, 1)
	go func() {
		pending, err := client.StartRequestStoredWithin(ctx, item.Topic, item, StoredMsgID(item), Keep{})
		starts <- start{pending: pending, err: err}
	}()
	testwait.Receive(t, "the PONG of the forward's flush to be withheld", flush.Withheld())
	testwait.Receive(t, "the stream's acknowledgement of the forward to reach the client", acknowledged)
	if err := marker.Publish(marked, nil); err != nil {
		t.Fatalf("publish the mark after the stream's acknowledgement: %v", err)
	}
	if _, err := marks.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("control: the mark sent after the stream's acknowledgement did not reach the client: %v", err)
	}
	flushes.Set(deadline)
	started := testwait.Receive(t, "the forward's send to end at its flush's timeout", starts)
	if started.err != nil {
		t.Fatalf("a stored forward whose flush timed out once the stream's acknowledgement was queued in its inbox answered %v at its send, want it pending with the acknowledgement for its Wait", started.err)
	}
	if !errors.Is(started.pending.unconfirmed, nats.ErrTimeout) {
		t.Fatalf("control: the forward's send ended with %v, want its flush's timeout", started.pending.unconfirmed)
	}
	ack, err := started.pending.Wait()
	if err != nil || ack.Sequence != 1 {
		t.Fatalf("the Wait of a stored forward whose flush timed out answered %+v, %v, want the stream's acknowledgement of sequence 1 from its inbox", ack, err)
	}
}

func TestAStoredForwardReadsTheOriginalAcknowledgementQueuedBesideAnUncertainRepeat(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	client := w.client
	item := internalBatchOf("T-R13-forward-beside", "forward-beside", 1)[0]
	responder := testnats.Connect(t, proxy.URL())
	var sends atomic.Int32
	if _, err := responder.Subscribe(item.Topic, func(msg *nats.Msg) {
		if sends.Add(1) > 1 {
			_ = msg.Respond([]byte("{}"))
		}
	}); err != nil {
		t.Fatalf("subscribe %s: %v", item.Topic, err)
	}
	if err := responder.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", item.Topic, err)
	}
	held := proxy.WithholdPublishAck(Stream, 1)
	defer held.Release()
	takes, released := make(chan func() bool, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	taking := func(queued func() bool) {
		select {
		case takes <- queued:
		default:
		}
		<-released
	}
	client.forwardRepeatTake.Store(&taking)
	pending, err := client.StartRequestStoredTo(item.Topic, item, StoredMsgID(item), time.Minute, Keep{})
	if err != nil {
		t.Fatalf("control: the forward answered %v at its send, want it pending", err)
	}
	testwait.Receive(t, "the stream's acknowledgement of the forward to be held", held.Held())
	pending.sent.arm()
	hearPublishRefusal(pending.watch.conn, permissionsViolationOf(item.Topic))
	type answer struct {
		ack StoredAck
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		ack, err := pending.Wait()
		answers <- answer{ack: ack, err: err}
	}()
	queued := testwait.Receive(t, "the forward's wait to find its inbox empty once the end of its repeat woke it", takes)
	held.Release()
	testwait.Eventually(t, "the original's acknowledgement and the repeat's result to be queued", func() bool {
		original, _, err := pending.replies.Pending()
		return err == nil && original > 0 && queued()
	})
	if got := sends.Load(); got != 2 {
		t.Fatalf("control: the responder heard %d sends of the forward, want the original and its repeat", got)
	}
	release()
	got := testwait.Receive(t, "the answer of the forward's wait", answers)
	if got.err != nil || got.ack.Sequence != 1 {
		t.Fatalf("a stored forward that heard a refusal of its subject answered %+v, %v, want the original's acknowledgement of sequence 1, which was queued beside the repeat's uncertain result", got.ack, got.err)
	}
}
