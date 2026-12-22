package bus

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replyArrives: the answer is the reply.
func (c *stateCell) replyArrives(t *testing.T) {
	got := testwait.Receive(t, "the answer of the request", c.ask(c.own, c.rig.at))
	if got.err != nil || string(got.value) != stateValue {
		t.Fatalf("the request through %s answered %q, %v; want the reply, %q", c.form.name, got.value, got.err, stateValue)
	}
}

// replyAlreadyQueued: a responder of the cell's own answers the request, and the request is held as
// its reply wait begins (replyWaitBegins) until that reply is queued in its inbox and the client's
// reconnect hook has seen the reconnect a ForceReconnect made. The answer is the queued reply, not
// the loss.
func (c *stateCell) replyAlreadyQueued(t *testing.T) {
	client := c.rig.client
	conn := c.rig.at.conn

	responder := testnats.Connect(t, c.rig.url)
	t.Cleanup(responder.Close)

	const subject = "queued-reply.request"
	responded := make(chan struct{}, 1)
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
		if err := msg.Respond([]byte(stateValue)); err == nil {
			responded <- struct{}{}
		}
	}); err != nil {
		t.Fatalf("subscribe responder: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush responder subscription: %v", err)
	}

	waiting := make(chan struct{}, 1)
	goOn := make(chan struct{})
	release := sync.OnceFunc(func() { close(goOn) })
	replyWait := func() {
		waiting <- struct{}{}
		<-goOn
	}
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	reqCtx, cancelReq := context.WithCancel(c.own)
	call := runCall(func() (*nats.Msg, error) {
		return c.form.call(reqCtx, client, subject)
	})
	t.Cleanup(func() {
		release()
		cancelReq()
		testwait.Receive(t, "the request goroutine to return during cleanup", call.done)
	})

	awaitFact := func(what string, fact <-chan struct{}) {
		t.Helper()
		select {
		case <-fact:
		case <-call.done:
			t.Fatalf("control: %s returned early while waiting for %s: reply=%v err=%v", c.form.name, what, call.value, call.err)
		case <-reqCtx.Done():
			t.Fatalf("control: gave up waiting for %s at the request's own deadline", what)
		}
	}
	awaitFact("request to begin reply wait", waiting)
	awaitFact("responder to answer request", responded)

	// The server delivers the responder's reply before answering the client's flush,
	// so the reply bytes are queued in the request's inbox once both flushes pass.
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control: flush responder reply: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control: flush client connection: %v", err)
	}

	beforeReconnects := conn.Stats().Reconnects
	reconnected := make(chan struct{}, 1)
	client.AddReconnectHook(func(_ context.Context, nc *nats.Conn) error {
		if nc.Stats().Reconnects > beforeReconnects {
			select {
			case reconnected <- struct{}{}:
			default:
			}
		}
		return nil
	})
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("control: force reconnect: %v", err)
	}
	awaitFact("client reconnect hook to observe the reconnect event", reconnected)

	release()
	reply, err := call.await(t, c.form.name+" to return queued reply")
	var got []byte
	if reply != nil {
		got = reply.Data
	}
	if err != nil || string(got) != stateValue {
		t.Fatalf("%s returned %q, %v when reply was already queued at connection loss; want %q, nil", c.form.name, string(got), err, stateValue)
	}
}

// dropWithTheReconnectHeld: the request waits for its withheld reply, and the hold drops the
// connection and refuses every reconnect (Cut) until the cell has the answer, the loss: it closes
// each connection an attempt of nats.go's makes as it accepts it, so each attempt fails at its
// handshake's first read, and nats.go's connection lock is free between attempts.
func (c *stateCell) dropWithTheReconnectHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	_, _ = c.requireLost(t, answers, reports, "the drop")
}

// dropWithTheCallbacksHeld is dropWithTheReconnectHeld with nats.go's callback goroutine held
// (holdCallbacks) from the drop's disconnect callback on, so neither the disconnect nor anything
// queued behind it reaches the client before the answer.
func (c *stateCell) dropWithTheCallbacksHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	holdCallbacks(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	_, _ = c.requireLost(t, answers, reports, "the drop")
}

// reconnectInPlace: the request waits for its withheld reply, the proxy holds the handshake of each
// connection made from then on (Freeze), and the hold drops the connection, which nats.go then
// dials again through the hold, its handshake held (heldAttempts). Once the cell has the answer,
// the loss at the drop, the proxy lets the handshake through and nats.go reconnects the connection
// in place.
func (c *stateCell) reconnectInPlace(t *testing.T) {
	conn := c.rig.at.conn
	reports := watchStatus(t, conn)
	answers := c.waitingForItsReply(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	c.rig.hold.Drop()
	_, _ = c.requireLost(t, answers, reports, "the drop before the reconnect in place")
	c.rig.proxy.Restore()
	testwait.Receive(t, "nats.go's report of the connection back, reconnected in place", reports.back)
	if got := c.rig.client.Connection(); got != conn {
		t.Fatalf("the client's connection is %p once nats.go reported it back, want %p, the one the request went out on, reconnected in place", got, conn)
	}
}

// forceReconnect: the request waits for its withheld reply, the proxy holds the handshake of each
// connection made from then on (Freeze), and the connection's ForceReconnect drops it, the
// reconnect that follows, which nats.go dials at once, held (heldAttempts). Once the cell has the
// answer, the loss, the proxy lets the handshake through and the connection is back, reconnected
// in place.
func (c *stateCell) forceReconnect(t *testing.T) {
	conn := c.rig.at.conn
	reports := watchStatus(t, conn)
	answers := c.waitingForItsReply(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force the connection to reconnect: %v", err)
	}
	_, _ = c.requireLost(t, answers, reports, "the ForceReconnect")
	c.rig.hold.Release()
	c.rig.proxy.Restore()
	testwait.Receive(t, "nats.go's report of the connection back after the ForceReconnect", reports.back)
}

// replacement: the request waits for its withheld reply, and the client severs its connection
// (Client.Sever), which resets its socket, closes it and dials its replacement, none of it held.
// The answer is the loss, and the cell logs its time after nats.go's report of the connection lost
// and after the client's report of the replacement (negative when the answer came first).
func (c *stateCell) replacement(t *testing.T) {
	old := c.rig.at.conn
	reports := watchStatus(t, old)
	answers := c.waitingForItsReply(t, c.own)
	replaced := watchReplacement(t, c.rig.client, old)
	c.rig.client.Sever()
	at, err := c.requireLost(t, answers, reports, "the replacement")
	c.rig.hold.Release()
	replacedAt := testwait.Receive(t, "the client's report of the connection that replaced the one it severed", replaced)
	t.Logf("the request through %s answered %s after the client reported the replacement: %v", c.form.name, at.Sub(replacedAt), err)
}

// closeOfARunningClientsConnection: the request waits for its withheld reply, the proxy holds the
// handshake of each connection made from then on (Freeze), so the client's replacement waits, and
// the connection is closed under the running client. The answer is the loss, and does not match
// nats.ErrConnectionClosed, and comes before the client has installed a replacement.
func (c *stateCell) closeOfARunningClientsConnection(t *testing.T) {
	old := c.rig.at.conn
	reports := watchStatus(t, old)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.proxy.Freeze()
	defer c.rig.proxy.Restore()
	old.Close()
	_, err := c.requireLost(t, answers, reports, "the close")
	if errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the request through %s answered %v at the close of the running client's connection, which matches nats.ErrConnectionClosed; want a loss that does not", c.form.name, err)
	}
	if conn := c.rig.client.ConnectedConn(); conn != nil && conn != old {
		t.Fatalf("the request through %s answered %v only once the client had replaced the closed connection, want it before the replacement", c.form.name, err)
	}
}

// ownStop: the request waits for its withheld reply and the client stops (Client.Close). The
// request the stop cut off, and one made on the stopped client, each answer
// nats.ErrConnectionClosed and not the loss (closedNotLost).
func (c *stateCell) ownStop(t *testing.T) {
	answers := c.waitingForItsReply(t, c.own)
	c.rig.client.Close()
	if got := testwait.Receive(t, "the answer of the request the client's stop cut off", answers); !closedNotLost(got.err) {
		t.Fatalf("the request through %s the client's stop cut off answered %q, %v; want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if got := testwait.Receive(t, "the answer of a request made on the stopped client", c.ask(c.own, c.rig.at)); !closedNotLost(got.err) {
		t.Fatalf("a request through %s made on the stopped client answered %q, %v; want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
}

// closeAnswerInTheRequestsOwnRun: the client severs its connection (Client.Sever) and replaces it,
// and the request goes out on a handle of the connection it replaced, whose close nats.go answers
// it with at once, while the client's connection, the replacement, stays connected and does not
// reconnect. A KeyValue's own call (callsAKeyValue) answers the loss, unsent and not
// nats.ErrConnectionClosed, which Reconnected matches (watchedOn): its caller retries on a handle
// its recovery moves to the client's connection. A JetStream context's request on that connection
// answers nats.ErrConnectionClosed, not the loss (closedNotLost).
func (c *stateCell) closeAnswerInTheRequestsOwnRun(t *testing.T) {
	old := c.rig.at
	c.rig.client.Sever()
	replacement := testwait.Until(t, "the client to install the connection that replaced the one it severed", func() (*nats.Conn, bool) {
		conn := c.rig.client.ConnectedConn()
		return conn, conn != nil && conn != old.conn
	})
	reconnects := replacement.Stats().Reconnects
	got := testwait.Receive(t, "the answer of the request on a handle of the replaced connection", c.ask(c.own, old))
	if callsAKeyValue(c.form) {
		if !errors.Is(got.err, ErrRequestLostWithConnection) || !RequestUnsent(got.err) || errors.Is(got.err, nats.ErrConnectionClosed) {
			t.Fatalf("the request through %s on a handle of the connection the client replaced answered %q, %v; want ErrRequestLostWithConnection, unsent, and not nats.ErrConnectionClosed", c.form.name, got.value, got.err)
		}
		if !Reconnected(c.own, got.err) {
			t.Fatalf("Reconnected did not match %v, the request through %s on a handle of the connection the client replaced, with the client connected", got.err, c.form.name)
		}
	} else if !closedNotLost(got.err) {
		t.Fatalf("the request through %s on a handle of the connection the client replaced answered %q, %v; want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if c.rig.client.ConnectedConn() != replacement || replacement.Stats().Reconnects != reconnects {
		t.Fatal("the client's connection did not stay the one connection, connected, with its reconnect count unmoved, while the request ran")
	}
}

// callsAKeyValue reports whether f's request is a call of a KeyValue's own on the handle it is
// given, which BoundedOn and BoundedOnConnection wait for (on.kv.Get); RequestOnConnection's goes
// through the handle's JetStream context (on.js).
func callsAKeyValue(f requestForm) bool {
	return f.name == "BoundedOn" || f.name == "BoundedOnConnection"
}

// flushFailedByADrop: the hold withholds both the request's reply and the PONG of its flush
// (HoldFlush), so the request waits in that flush, and then drops the connection and refuses every
// reconnect (Cut), which fails the flush. Once the cell has the answer, the loss, the hold lets the
// connection back.
func (c *stateCell) flushFailedByADrop(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	c.rig.hold.Hold(stateSubject)
	flush := c.rig.hold.HoldFlush(stateSubject)
	answers := c.ask(c.own, c.rig.at)
	awaitBefore(t, answers, flush.Withheld(), "the hold to withhold the PONG of the request's flush")
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	_, _ = c.requireLost(t, answers, reports, "the drop that failed the flush")
}

// madeWhileDown: the hold drops the connection and refuses every reconnect (Cut), and once nats.go
// has reported the drop the request is made: it has begun once it has read its context
// (contextRead), as each form does first. The proxy holds back every send of the request
// (Withhold) and the hold lets the connection back. The request waits for the connection within its
// own deadline: nothing it sends reaches the server while the connection is down, and its send is
// held back once the connection is back, before the request has answered; once that send is let
// through, the answer is the reply, and the server has had that one send.
func (c *stateCell) madeWhileDown(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	testwait.Receive(t, "nats.go's report of the drop", reports.lost)
	c.rig.sends.Arm(0)
	ctx, begun := contextRead(c.own)
	answers := c.ask(ctx, c.rig.at)
	awaitBefore(t, answers, begun, "the request made while the connection is down to read its context")
	if sent := c.rig.sends.Sent(); sent != 0 {
		t.Fatalf("the server had %d sends of the request made while the connection was down, before the connection was back; want none", sent)
	}
	send := c.rig.proxy.Withhold(stateSubject, "")
	defer send.Release()
	c.rig.hold.Restore()
	awaitBefore(t, answers, send.Held(), "the request's send once the connection is back")
	send.Release()
	got := testwait.Receive(t, "the answer of the request made while the connection was down", answers)
	if got.err != nil || string(got.value) != stateValue {
		t.Fatalf("the request through %s made while the connection was down answered %q, %v once it was back; want the reply, %q", c.form.name, got.value, got.err, stateValue)
	}
	if sent := c.rig.sends.Sent(); sent != 1 {
		t.Fatalf("the server had %d sends of the request made while the connection was down, want one, once the connection was back", sent)
	}
}

// contextEndsFirst: the request waits for its withheld reply and its caller cancels its context.
// The answer is context.Canceled, and not the loss.
func (c *stateCell) contextEndsFirst(t *testing.T) {
	ctx, cancel := context.WithCancel(c.own)
	defer cancel()
	answers := c.waitingForItsReply(t, ctx)
	cancel()
	got := testwait.Receive(t, "the answer of the request whose caller's context ended", answers)
	if !errors.Is(got.err, context.Canceled) || errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request through %s whose caller's context ended answered %q, %v; want context.Canceled and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if c.own.Err() != nil {
		t.Fatalf("the request through %s answered %v only once its own deadline had ended, want it at its caller's cancel", c.form.name, got.err)
	}
}
