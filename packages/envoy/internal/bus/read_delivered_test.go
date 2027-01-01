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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// ReadDelivered waits for the replies its connection had read when the link drops under its flush.
// nats.go answers a flush whose PONG a drop lost with ErrConnectionClosed, since its read loop
// clears the pending flushes at the drop (processOpErr, clearPendingFlushCalls in v1.55.0), and it
// reconnects the same connection: the replies it read before the drop are still queued on their
// subscription, and their handler still runs. Those replies are the ones the read exists for.
//
// The row holds the reply handler on a first reply and has a second reply queued behind it, read
// by the connection (the subscription's pending count reads 2: nats.go lowers it only once a
// handler returns, so the held first reply still counts). It has the reply hold keep the PONG of
// ReadDelivered's flush (testnats.ReplyHold.HoldFlush, which keeps the PONG of the first PING after
// a publish on its prefix, so the row publishes there just before the read), and drops the link
// once that PONG is kept, while the flush waits for it. ReadDelivered must give no answer through
// the reconnect that follows while the handler is held, and must answer nil once the handler, let
// go, has handled both replies.
//
// The control: ReadDelivered as it was, which returned the flush's error, answers
// ErrConnectionClosed at the drop, before the held handler ran.
func TestReadDeliveredWaitsForTheRepliesItsConnectionReadWhenTheLinkDropsUnderItsFlush(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers through the reply hold: %v", err)
	}
	t.Cleanup(consumers.Close)

	inbox := consumers.NewInbox()
	arrived, let := make(chan struct{}), make(chan struct{})
	var arriving, letting sync.Once
	letGo := func() { letting.Do(func() { close(let) }) }
	t.Cleanup(letGo)
	var handled atomic.Int64
	if err := consumers.SubscribeReplies(inbox+".>", func(*nats.Msg) {
		arriving.Do(func() { close(arrived) })
		<-let
		handled.Add(1)
	}); err != nil {
		t.Fatalf("subscribe the reply handler: %v", err)
	}
	responder := testnats.Connect(t, url)
	if err := responder.Publish(inbox+".first", []byte("done")); err != nil {
		t.Fatalf("publish the first reply: %v", err)
	}
	testwait.Receive(t, "the first reply to reach the reply handler, which holds it", arrived)
	if err := responder.Publish(inbox+".second", []byte("done")); err != nil {
		t.Fatalf("publish the second reply: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the second reply: %v", err)
	}
	consumers.client.subscriptionsMu.Lock()
	replies := consumers.client.coreSubscriptions[inbox+".>"].active
	consumers.client.subscriptionsMu.Unlock()
	testwait.Until(t, "the connection to read the second reply and queue it behind the held handler", func() (string, bool) {
		queued, _, err := replies.Pending()
		return fmt.Sprintf("%d pending (%v)", queued, err), err == nil && queued == 2
	})

	conn := consumers.client.Connection()
	reconnected := conn.StatusChanged(nats.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reconnected) })
	const marked = "read-delivered.flush"
	flush := hold.HoldFlush(marked)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Hour)
	defer cancel()
	if err := consumers.Publish(ctx, &nats.Msg{Subject: marked + ".mark"}, nil); err != nil {
		t.Fatalf("publish the mark whose next PING the reply hold keeps the PONG of: %v", err)
	}
	answer := make(chan error, 1)
	go func() { answer <- consumers.ReadDelivered(ctx) }()
	testwait.Receive(t, "the reply hold to keep the PONG of ReadDelivered's flush", flush.Withheld())
	hold.Drop()
	select {
	case err := <-answer:
		t.Fatalf("ReadDelivered answered %v once the link dropped under its flush, with %d of the 2 replies its connection read handled; want it to wait for the held handler", err, handled.Load())
	case <-reconnected:
	case <-ctx.Done():
		t.Fatalf("the session consumers' connection did not reconnect through the reply hold after the drop: %v", context.Cause(ctx))
	}
	letGo()
	err = testwait.Receive(t, "ReadDelivered to answer once the held reply handler was let go", answer)
	if n := handled.Load(); err != nil || n != 2 {
		t.Fatalf("ReadDelivered answered %v with %d of the 2 replies its connection read handled, want nil once both were", err, n)
	}
}

// ReadDelivered answers at its caller's bound while nats.go holds its connection lock through a
// reconnect's handshake. Each step of the read takes that lock: the read of the connection's
// status, the flush's PING and the barrier's queueing. Made on the caller's goroutine, the read
// would hold a relay's pause or hand-back (cmd/listener readReplies) until the attempt ended,
// past the bound the relay gave it. The row holds a reconnect's handshake under a connect timeout
// of the test's own (HoldReconnectUntilEnded), so the held attempt ends only when the row ends it,
// and requires a read under a ctx bounded at heldBound to answer ctx's context.DeadlineExceeded
// within that attempt (HandshakeHold.AnswersWithinAttempt), and not before its bound.
//
// The controls: before the hold, and once it is released and the connection is back, the read
// answers nil. The negative control is ReadDelivered on the caller's goroutine, as it was: it
// gives no answer while the attempt is held, so the wait for its answer gives up.
func TestReadDeliveredAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	consumers := sessionConsumersOn(client, 0, nil)
	if err := consumers.SubscribeReplies(consumers.NewInbox()+".>", func(*nats.Msg) {}); err != nil {
		t.Fatalf("subscribe a reply handler: %v", err)
	}
	reads := func(t *testing.T, when string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Hour)
		defer cancel()
		if err := consumers.ReadDelivered(ctx); err != nil {
			t.Fatalf("control: ReadDelivered %s answered %v, want nil", when, err)
		}
	}
	reads(t, "before the hold")

	hold.HoldReconnectUntilEnded(t, conn)
	answers := hold.AnswersWithinAttempt(t, conn, "ReadDelivered during the held handshake", func() error {
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		err := consumers.ReadDelivered(ctx)
		if took := time.Since(began); took < heldBound {
			return fmt.Errorf("%w, after %s, before its bound of %s", err, took, heldBound)
		}
		return err
	})
	if err := answers[0]; !errors.Is(err, context.DeadlineExceeded) || err.Error() != context.DeadlineExceeded.Error() {
		t.Errorf("ReadDelivered answered %v during the held handshake, want %v at its bound", err, context.DeadlineExceeded)
	}

	releaseUntilConnected(t, hold, conn)
	reads(t, "once the hold was released")
}

func TestFlushAnswersAtItsBoundDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	consumers := sessionConsumersOn(client, 0, nil)
	flushes := func(t *testing.T, when string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Hour)
		defer cancel()
		if err := consumers.Flush(ctx); err != nil {
			t.Fatalf("control: Flush %s answered %v, want nil", when, err)
		}
	}
	flushes(t, "before the hold")

	hold.HoldReconnectUntilEnded(t, conn)
	answers := hold.AnswersWithinAttempt(t, conn, "Flush during the held handshake", func() error {
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		err := consumers.Flush(ctx)
		if took := time.Since(began); took < heldBound {
			return fmt.Errorf("%w, after %s, before its bound of %s", err, took, heldBound)
		}
		return err
	})
	if err := answers[0]; !errors.Is(err, context.DeadlineExceeded) || err.Error() != context.DeadlineExceeded.Error() {
		t.Errorf("Flush answered %v during the held handshake, want %v at its bound", err, context.DeadlineExceeded)
	}

	releaseUntilConnected(t, hold, conn)
	flushes(t, "once the hold was released")
}
