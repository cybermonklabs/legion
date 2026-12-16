package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A request on a connection no client owns (RequestConfirmedMsgOnConn) under its caller's lock
// (WithLockHeld) answers the loss, unsent and naming no client, once its bound of ConnLockWait runs
// out while nats.go's connection lock holds its watch of the connection, with the lock still held,
// and sends nothing: the watch's reads of the connection's life and reconnect count (watchUnowned)
// are given ConnLockWait (readHeldWithin). The row takes the lock as the watch's read begins
// (heldStateReadBegins), once the wait before it has read the connection up (awaitConnectedFor),
// on a connection that stays connected. It holds the request's bounds until it holds the lock
// (holdLockWait), so the wait's own read cannot run out on a loaded machine, then lets them run and
// waits for the answer with no bound of its own.
//
// The control is the watch read within ctx alone (readWithin): it waits for the lock, and the row
// gives up waiting for its answer.
func TestALockHeldRequestOnAnUnownedConnectionAnswersTheLossWhenItsWatchWaitsForNatsLock(t *testing.T) {
	// Not parallel: it sets heldStateReadBegins, a hook of the whole package.
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	unowned := testnats.Connect(t, hold.URL())
	subject, responder, counted := answeringSubject(t, "unowned-watch")
	taken := make(chan lockTake, 1)
	seam := takeLockOnce(t, hold, unowned, taken)
	begins := func(conn *nats.Conn) {
		if conn == unowned {
			seam()
		}
	}
	heldStateReadBegins.Store(&begins)
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held, letGo, _ := holdLockWait(t, ctx)
	answer := make(chan error, 1)
	go func() {
		_, err := RequestConfirmedMsgOnConn(WithLockHeld(held), unowned, &nats.Msg{Subject: subject, Data: []byte("{}")})
		answer <- err
	}()
	take := receiveTake(t, taken, answer)
	err := answeredWhileHeld(t, unowned, letGo, "a request on a connection no client owns whose watch waits for nats.go's lock", answer)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Errorf("the request on a connection no client owns answered %v (unsent: %t) while nats.go's lock held its watch, want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err))
	}
	take.release()
	if reached := requestsReached(t, unowned, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

// A request under its caller's lock (WithLockHeld) whose answer is an error it names while
// nats.go's connection lock is held, its ctx still running, names it once its bound of ConnLockWait
// runs out, with the lock still held: the read of the connection's state that names the error
// (namedOn) is given ConnLockWait (namedHeldOn), and a read that has not answered by then names the
// error one made while nats.go reconnects the connection, with the error kept in the chain.
//
// The request goes to a subject nothing subscribes, so the server answers it with no responders.
// The row takes the lock as the request's wait for its reply begins (replyWaitBegins), once the
// publish's flush has answered, which the server sends after that answer, so the answer is already
// in the inbox: the wait takes it with the lock held (nats.ErrNoResponders), and the request then
// names that error. The row holds the request's bounds until it holds the lock (holdLockWait), so
// none of the request's steps before its wait for the reply can run out on a loaded machine, then
// lets them run and waits for the answer with no bound of its own.
//
// The control is the error named within ctx alone (namedOn): the read waits for the lock, and the
// row gives up waiting for its answer.
func TestALockHeldRequestNamesItsErrorWithinConnLockWaitWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	taken := make(chan lockTake, 1)
	seam := takeLockOnce(t, hold, conn, taken)
	client.replyWaitBegins.Store(&seam)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held, letGo, _ := holdLockWait(t, ctx)
	answer := make(chan error, 1)
	go func() {
		_, err := client.requestConfirmed(WithLockHeld(held), fmt.Sprintf("held-send.no-responders.%d", time.Now().UnixNano()), []byte("{}"))
		answer <- err
	}()
	take := receiveTake(t, taken, answer)
	err := answeredWhileHeld(t, conn, letGo, "a request whose error is named while nats.go's lock is held", answer)
	if !errors.Is(err, nats.ErrNoResponders) || !errors.Is(err, ErrReconnecting) || ctx.Err() != nil {
		t.Errorf("the request answered %v (ctx: %v) while nats.go's lock held the read that names its error, want nats.ErrNoResponders named as made while nats.go reconnects, while ctx runs", err, ctx.Err())
	}
	take.release()
}

// An update of an existing consumer (UpdateExistingConsumer) under its caller's lock
// (WithLockHeld) answers the loss, unsent, once its bound of ConnLockWait runs out while nats.go's
// connection lock holds its read of the server's version, with the lock still held, and sends
// nothing: the read is given ConnLockWait (readHeldWithin). The row takes the lock as that read
// begins (heldStateReadBegins), once the wait before it has read the connection up
// (connForRequest), on a connection that stays connected. It holds the update's bounds until it
// holds the lock (holdLockWait), so the wait's own read cannot run out on a loaded machine, then
// lets them run and waits for the answer with no bound of its own.
//
// The control is the version read on the caller's goroutine with no bound: it waits for the lock,
// and the row gives up waiting for its answer.
func TestALockHeldConsumerUpdateAnswersTheLossWhenItsVersionReadWaitsForNatsLock(t *testing.T) {
	// Not parallel: it sets heldStateReadBegins, a hook of the whole package.
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	taken := make(chan lockTake, 1)
	seam := takeLockOnce(t, hold, conn, taken)
	begins := func(read *nats.Conn) {
		if read == conn {
			seam()
		}
	}
	heldStateReadBegins.Store(&begins)
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held, letGo, _ := holdLockWait(t, ctx)
	answer := make(chan error, 1)
	go func() {
		_, err := client.UpdateExistingConsumer(WithLockHeld(held), Stream, nats.ConsumerConfig{Durable: "held-send-version-read"})
		answer <- err
	}()
	take := receiveTake(t, taken, answer)
	err := answeredWhileHeld(t, conn, letGo, "a consumer update whose version read waits for nats.go's lock", answer)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Errorf("the consumer update answered %v (unsent: %t) while nats.go's lock held its read of the server's version, want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err))
	}
	take.release()
}

// A consumer call under its caller's lock (WithLockHeld) on a client with a marker gate
// (requestGated) answers the loss, unsent, once its bound of ConnLockWait runs out while nats.go's
// connection lock is held as its send begins, with the lock still held, and publishes nothing: the
// gate's read of the connection (markerGate.admits, which reads its status) is the request's send's
// (sendConfirmedOn), made on the held send's goroutine, which the caller waits for within
// ConnLockWait until the publish begins (heldSend), and never on the caller's goroutine. The gate is
// open for the connection, so the read is made. The row takes the lock as the send begins
// (beforeRequestSend), on a connection that stays connected. It holds the request's bounds until it
// holds the lock (holdLockWait), so the reads before its send cannot run out on a loaded machine,
// then lets them run and waits for the answer with no bound of its own.
//
// The control is the marker read on the caller's goroutine before the send: it waits for the lock,
// and the row gives up waiting for its answer.
func TestALockHeldGatedRequestReadsTheMarkerOffItsGoroutine(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "gated")
	gate := &markerGate{}
	gate.openFor(conn, conn.Stats().Reconnects)
	client.marker.Store(gate)
	if err := client.MarkerUnread(); err != nil {
		t.Fatalf("control: the marker gate is shut (%v), so the gated request would read nothing of nats.go's for it", err)
	}
	before := conn.NumSubscriptions()
	taken := make(chan lockTake, 1)
	seam := takeLockOnce(t, hold, conn, taken)
	beforeSend.Store(&seam)

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held, letGo, _ := holdLockWait(t, ctx)
	answer := make(chan error, 1)
	go func() {
		_, err := client.requestGated(WithLockHeld(held), &nats.Msg{Subject: subject, Data: []byte("{}")})
		answer <- err
	}()
	take := receiveTake(t, taken, answer)
	err := answeredWhileHeld(t, conn, letGo, "a gated request made under a held lock", answer)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrMarkerUnread) {
		t.Errorf("the gated request answered %v (unsent: %t) while nats.go's lock held its send, want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err))
	}
	take.release()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the held send's inbox to be gone once the lock was let go",
		func() bool { return conn.NumSubscriptions() == before })
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the gated request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

// Every request of a client every caller of which holds a lock across its requests
// (withLossAtOnce, the session consumers' client) is bounded as a request under the mark is, with
// no mark on its ctx (Client.lockHeld): it answers the loss, unsent, once its bound of ConnLockWait
// runs out while nats.go's connection lock holds its send before the publish, with the lock still
// held, and publishes nothing. The row takes the lock as each request's send begins
// (beforeRequestSend), on a connection that stays connected: requestConfirmed, the form of the
// client's consumer calls, and RequestCore. It holds each request's bounds until it holds the lock
// (holdLockWait), so the reads before its send cannot run out on a loaded machine, then lets them
// run and waits for the answer with no bound of its own.
//
// The control is lockHeld reading the mark alone: each request then subscribes on its caller's
// goroutine, waits for the lock, and the row gives up waiting for its answer.
func TestALockHeldBoundCoversEveryRequestOfALossAtOnceClientWithNoMark(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := proxiedClient(t, withLossAtOnce(), WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "loss-at-once")
	before := conn.NumSubscriptions()
	for _, form := range []struct {
		name string
		call func(ctx context.Context) error
	}{
		{name: "requestConfirmed", call: func(ctx context.Context) error {
			_, err := client.requestConfirmed(ctx, subject, []byte("{}"))
			return err
		}},
		{name: "RequestCore", call: func(ctx context.Context) error {
			_, err := client.RequestCore(ctx, subject, conn.NewInbox(), nil)
			return err
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			taken := make(chan lockTake, 1)
			seam := takeLockOnce(t, hold, conn, taken)
			beforeSend.Store(&seam)
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()
			held, letGo, _ := holdLockWait(t, ctx)
			answer := make(chan error, 1)
			go func() { answer <- form.call(held) }()
			take := receiveTake(t, taken, answer)
			err := answeredWhileHeld(t, conn, letGo, form.name+" of a client that answers the loss at once, with no mark", answer)
			if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
				t.Errorf("%s answered %v (unsent: %t) while nats.go's lock held its send before the publish, want ErrRequestLostWithConnection, unsent", form.name, err, RequestUnsent(err))
			}
			take.release()
			testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the held send's inbox to be gone once the lock was let go",
				func() bool { return conn.NumSubscriptions() == before })
			if reached := requestsReached(t, conn, responder, counted); reached != 0 {
				t.Errorf("%s answered unsent and %d request(s) reached the responder's subject", form.name, reached)
			}
		})
	}
}
