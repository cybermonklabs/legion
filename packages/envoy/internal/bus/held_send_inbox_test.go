package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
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
// On the commit before this fix the row fails at the count of the connection's subscriptions it
// reads once the sender's goroutine has ended: the sender owned the inbox and unsubscribed
// it, so that count is the one the connection held before the inbox was subscribed rather than one
// above it. Its read of the reply still answers, since the row holds the sender until after that
// read; a caller whose sender is not held reads nats.ErrBadSubscription there instead, which is
// the loss of a reply this fix prevents.
func TestAHeldSendLeftAfterItsPublishKeepsItsInboxForAQueuedReply(t *testing.T) {
	t.Parallel()
	client, _ := proxiedClient(t, withLossAtOnce())
	conn := client.Connection()
	before := conn.NumSubscriptions()
	inbox := conn.NewInbox()
	// The send's publish goes to a subject of its own and names no reply subject: a request into
	// its own inbox would be the first message the caller reads there, and one that named the
	// inbox on a subject nothing subscribes would draw the server's no-responders answer into it
	// (nats.go asks for those at its CONNECT). The row publishes the reply itself.
	subject := fmt.Sprintf("held-send.inbox.%d", time.Now().UnixNano())
	sending := make(chan struct{})
	var sender atomic.Uint64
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
			sender.Store(goroutinetest.ID())
			if err := publish(&nats.Msg{Subject: subject, Data: []byte("sent")}); err != nil {
				return err
			}
			close(sending)
			<-release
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
	// The sender's goroutine has ended, so whatever it does with the inbox it has done.
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the held send's sender goroutine to end",
		func() bool { return !goroutinetest.Live(sender.Load()) })
	if conn.NumSubscriptions() != before+1 {
		t.Fatalf("the connection holds %d subscriptions, want the caller's inbox still subscribed (%d before it): the sender ended it", conn.NumSubscriptions(), before)
	}
	// The caller's own end of the inbox, off its goroutine, is the one cleanup it gets.
	endReplies(result.inbox, false)
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the caller's inbox to be gone once it ended it",
		func() bool { return conn.NumSubscriptions() == before })
}

// A held send its caller left before its publish passed the gate is the sender's to end: nothing
// was published, so no reply can be queued in its inbox, and the caller answers the loss, unsent
// (heldSend.wait at the watch's end with the gate still open). The row holds the send before its
// publish, ends the caller's wait, and requires the loss, unsent, with no inbox handed to the
// caller; then it lets the sender go and requires the connection to hold no inbox of that send.
//
// On the commit that gave the caller every inbox, the row fails where it requires no inbox: the
// caller is handed one it does not own, and the inbox then stays subscribed with nobody to end it,
// which the row's last read of the connection's subscriptions would catch too.
func TestAHeldSendLeftBeforeItsPublishIsEndedByItsSender(t *testing.T) {
	t.Parallel()
	client, _ := proxiedClient(t, withLossAtOnce())
	conn := client.Connection()
	before := conn.NumSubscriptions()
	inbox := conn.NewInbox()
	subject := fmt.Sprintf("held-send.unsent.%d", time.Now().UnixNano())
	subscribed := make(chan struct{})
	var sender atomic.Uint64
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	send := client.startHeldSend(conn,
		func() (*nats.Subscription, error) {
			replies, err := conn.SubscribeSync(inbox)
			if err == nil {
				sender.Store(goroutinetest.ID())
				close(subscribed)
			}
			return replies, err
		},
		func(publish func(*nats.Msg) error) error {
			<-release
			return publish(&nats.Msg{Subject: subject, Data: []byte("sent")})
		})
	testwait.Receive(t, "the held send's inbox to be subscribed", subscribed)

	watched, cancel := context.WithCancel(context.Background())
	cancel()
	result, answered, unsent := send.wait(watched)
	if answered || !unsent {
		t.Fatalf("the caller's wait answered %t (unsent %t), want it left before the publish, with nothing sent", answered, unsent)
	}
	if result.inbox != nil {
		t.Fatal("the caller was handed the inbox of a send that published nothing, which its sender ends")
	}
	close(release)
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the held send's sender goroutine to end",
		func() bool { return !goroutinetest.Live(sender.Load()) })
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the sender to end the inbox of the send the caller left",
		func() bool { return conn.NumSubscriptions() == before })
}

// A stored forward whose caller holds a lock across it (WithLockHeld), whose caller's wait for its
// held send the connection's loss ended once the publish had passed the gate, and whose
// acknowledgement the stream had already put in its inbox, answers that acknowledgement: the caller
// is handed the inbox (heldSend.leave), the loss goes to the forward's Wait because the
// acknowledgement is queued there (startStoredForward), and Wait answers it over the loss, as it
// does for a forward made with no lock held
// (TestAConfirmedRequestWhoseAnswerIsInItsInboxAtTheDropAnswersIt).
//
// The row holds the forward's flush on the held send's goroutine, before nats.go sends its PING
// (pausedFlushClock), so the publish has gone out and the sender has not answered. It waits until
// the stream's acknowledgement has reached a subscription on every inbox of the client's
// connection and flushes that connection once more, so the forward's own inbox holds it too, then
// cuts the link. The caller's wait ends at that loss with the flush still held, and
// StartRequestStoredWithin must answer a forward whose Wait answers the stored sequence. No bound of
// ConnLockWait of the forward runs out (lockWaitHeldForGood), so none answers the loss, unsent,
// before the publish reaches the gate on a loaded machine.
//
// The control is the hand-off to Wait refused to a forward whose caller holds a lock:
// StartRequestStoredWithin then answers the loss, and the row fails there.
func TestALockHeldForwardLeftAfterItsGateWithItsAcknowledgementQueuedAnswersIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	hold := testnats.StartReplyHold(t, uri)
	flush := &pausedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
	client, err := Connect([]string{hold.URL()}, WithWindowClock(flush), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(flush.unblock)
	conn := client.Connection()
	answered := make(chan *nats.Msg, 16)
	if _, err := conn.ChanSubscribe("_INBOX.>", answered); err != nil {
		t.Fatalf("subscribe to every inbox of the client's connection: %v", err)
	}
	flushConn(t, "the client's subscription to its inboxes", conn)
	subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_forward_queued_%d", time.Now().UnixNano()))

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	type start struct {
		forward *PendingForward
		err     error
	}
	starts := make(chan start, 1)
	flush.armed.Store(true)
	go func() {
		forward, err := client.StartRequestStoredWithin(WithLockHeld(lockWaitHeldForGood(ctx)), subject, contracts.Envelope{EventID: "evt-held-forward-queued", Topic: subject}, "held-forward-queued", Keep{})
		starts <- start{forward: forward, err: err}
	}()
	testwait.Receive(t, "the held forward's flush", flush.entered)
	testwait.Receive(t, "the stream's acknowledgement on the client's connection", answered)
	// nats.go's one read loop hands on every message the server sent before this flush's PONG,
	// the copy for the forward's own inbox among them.
	flushConn(t, "the client's connection once the acknowledgement came", conn)
	hold.Cut()
	t.Cleanup(hold.Restore)
	got := testwait.Receive(t, "the held forward's start to answer at the loss, its flush still held", starts)
	if got.err != nil || got.forward == nil {
		t.Fatalf("a held forward whose acknowledgement was in its inbox at the loss answered %v (the loss: %t, unsent: %t), want a forward whose Wait answers that acknowledgement", got.err, errors.Is(got.err, ErrRequestLostWithConnection), RequestUnsent(got.err))
	}
	ack, err := got.forward.Wait()
	if err != nil || ack.Sequence == 0 {
		t.Fatalf("the Wait of a held forward whose acknowledgement was in its inbox at the loss answered %+v, %v, want the stream's stored sequence", ack, err)
	}
	flush.unblock()
}

// A call under its caller's lock (WithLockHeld) on a bucket handle of a connection no client owns
// any more - its client was closed, which is how a handle outlives its owner - starts, and answers
// nats.go's own answer for that close, which its caller reads as lasting. Only a connection nats.go
// is connecting or reconnecting answers the loss at once there (awaitConnectedFor): a closed one
// has no reconnect to wait for, and a wait that answered the loss with no client would take the
// close away from the handle's own naming (watchedOn, lostIfClosed).
//
// No bound of ConnLockWait of the call runs out (lockWaitHeldForGood): the read of the status of a
// connection that is up answers at once, and a bound that ran out on a loaded machine would answer
// the loss the row must not read.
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
	_, answeredCall, err := BoundedOn(WithLockHeld(lockWaitHeldForGood(ctx)), kv, func() (struct{}, error) {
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
// No bound of ConnLockWait of either call runs out (lockWaitHeldForGood), for the reason the closed
// connection's row gives.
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
	held := WithLockHeld(lockWaitHeldForGood(ctx))
	_, answeredCall, err := BoundedOn(held, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if answeredCall || !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a marked call on the handle of the replaced connection answered %v (answered %t), want the loss, unsent, and not nats.ErrConnectionClosed", err, answeredCall)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("Reconnected did not match %v, so the loss names no client and its caller reads it as lasting", err)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := BoundedOn(held, fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a marked call on a handle of the client's connection answered %v, want the bucket's own answer", err)
	}
}
