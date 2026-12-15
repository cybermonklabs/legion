package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A held send its caller left once its publish had passed the gate leaves that caller the reply
// inbox, so a reply already queued there is still read (readyReply) before the inbox ends: the
// caller answers the loss with its send not known, and a reply the server had already sent wins
// over it, as a request's does on every other path. The sender ends the inbox only for a send the
// caller left before the publish, which published nothing and can draw no reply.
//
// The row drives heldSend itself, since the order it needs is the one a row through a request
// cannot build: the publish passed the gate, a reply is in the inbox, and the sender has not
// finished. Its subscribe is the row's own inbox subscription, so the row can publish the reply to
// it; its send passes the gate and then waits for the row; and the row ends the caller's wait
// (watched) once the reply is in the inbox. The caller must be handed that inbox, own it, and read
// the reply from it.
//
// The control is the commit before this fix: the sender's unsubscribe runs first and the caller's
// read of the inbox answers nats.ErrBadSubscription, so the reply is lost.
func TestAHeldSendLeftAfterItsPublishKeepsItsInboxForAQueuedReply(t *testing.T) {
	t.Parallel()
	client, _ := proxiedClient(t, withLossAtOnce())
	conn := client.Connection()
	before := conn.NumSubscriptions()
	inbox := conn.NewInbox()
	// The request goes to a subject of its own: a request published into its own inbox would be
	// the first message the caller reads there, where the row reads the reply the server sent.
	subject := fmt.Sprintf("held-send.inbox.%d", time.Now().UnixNano())
	sending, finished := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	send := client.startHeldSend(conn,
		func() (*nats.Subscription, error) { return conn.SubscribeSync(inbox) },
		func(publish func(*nats.Msg) error) error {
			if err := publish(&nats.Msg{Subject: subject, Reply: inbox, Data: []byte("sent")}); err != nil {
				return err
			}
			close(sending)
			<-release
			close(finished)
			return nil
		})
	testwait.Receive(t, "the held send's publish to pass its gate", sending)
	if err := conn.Publish(inbox, []byte("answer")); err != nil {
		t.Fatalf("publish the reply into the held send's inbox: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the reply into the held send's inbox: %v", err)
	}

	watched, cancel := context.WithCancel(context.Background())
	cancel()
	result, answered, unsent := send.wait(watched)
	if answered || unsent {
		t.Fatalf("the caller's wait answered %t (unsent %t), want it left with the publish begun", answered, unsent)
	}
	if result.inbox == nil {
		t.Fatal("the caller was handed no inbox, so a reply queued in it is lost")
	}
	reply := readyReply(result.inbox)
	if reply == nil || string(reply.Data) != "answer" {
		t.Fatalf("the caller read %v from the inbox it was left, want the queued reply: the sender ended the inbox first", reply)
	}
	close(release)
	// The sender's goroutine has ended, so whatever it does with the inbox it has done (done).
	testwait.Receive(t, "the held send's sender to finish its send", finished)
	testwait.Receive(t, "the held send's sender goroutine to end", send.done)
	if conn.NumSubscriptions() != before+1 {
		t.Fatalf("the connection holds %d subscriptions, want the caller's inbox still subscribed (%d before it): the sender ended it", conn.NumSubscriptions(), before)
	}
	// The caller's own end of the inbox, off its goroutine, is the one cleanup it gets.
	endReplies(result.inbox, false)
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the caller's inbox to be gone once it ended it",
		func() bool { return conn.NumSubscriptions() == before })
}

// A call under its caller's lock (WithLockHeld) on a bucket handle of a connection no client owns
// any more - its client was closed, which is how a handle outlives its owner - starts, and answers
// nats.go's own answer for that close, which its caller reads as lasting. Only a connection nats.go
// is connecting or reconnecting answers the loss at once there (awaitConnectedFor): a closed one
// has no reconnect to wait for, and a wait that answered the loss with no client would take the
// close away from the handle's own naming (watchedOn, lostIfClosed).
//
// The control is the commit before this fix, where a closed connection read as down and the call
// answered ErrRequestLostWithConnection, naming no client, without starting.
func TestALockHeldCallOnAClosedUnownedConnectionAnswersNatsClose(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the handle's client: %v", err)
	}
	conn := client.Connection()
	streams, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the jetstream context: %v", err)
	}
	kv := NewKeyValue(namedBucket{name: "held-closed"}, nil, streams)
	closeClient(t, client)
	if clientOwning(conn) != nil {
		t.Fatal("control: a closed client still owns its connection, so this row does not read the no-owner wait")
	}

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	var calls int
	_, answeredCall, err := BoundedOn(WithLockHeld(ctx), kv, func() (struct{}, error) {
		calls++
		return struct{}{}, conn.Flush()
	})
	if calls != 1 {
		t.Fatalf("the call ran %d times, want once: a closed connection has no reconnect to wait for", calls)
	}
	if !errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the call on the closed connection answered %v (answered %t), want nats.go's close answer, not the loss", err, answeredCall)
	}
}

// A call under its caller's lock on a bucket handle of a connection its running client replaced,
// which nats.go closed, answers that client's loss, unsent, as an unmarked call on that handle does
// (watchedOn, TestAReadAnsweredForItsConnectionsCloseBeforeTheLifeEndsIsLost): the wait before it
// lets a closed connection through (awaitConnectedFor), so the call is made and nats.go's close
// answer is named by the handle's own client. A loss that named no client would leave Reconnected
// reporting false, and the caller would read a connection it can still use as gone for good.
//
// The control is the commit before this fix, where the wait read the closed connection as down and
// answered a loss naming no client, with the call never made.
func TestALockHeldCallOnAReplacedConnectionAnswersItsClientsLoss(t *testing.T) {
	t.Parallel()
	relay := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv := lostReplyBucket(t, client)
	replaced := client.Connection()
	replaced.Close()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the client to replace its closed connection",
		func() bool { return client.Connected() && client.Connection() != replaced })

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	_, answeredCall, err := BoundedOn(WithLockHeld(ctx), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if answeredCall || !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a marked call on the handle of the replaced connection answered %v (answered %t), want the loss, unsent, and not nats.ErrConnectionClosed", err, answeredCall)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("Reconnected did not match %v, so the loss names no client and its caller reads it as lasting", err)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := BoundedOn(WithLockHeld(ctx), fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a marked call on a handle of the client's connection answered %v, want the bucket's own answer", err)
	}
}
