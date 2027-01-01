//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (c *stateCell) replyArrives(t *testing.T) {
	got := testwait.Receive(t, "the answer of the request", c.ask(c.own, c.rig.at))
	if got.err != nil || string(got.value) != stateValue {
		t.Fatalf("the request through %s answered %q, %v; want the reply, %q", c.form.name, got.value, got.err, stateValue)
	}
}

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

func (c *stateCell) dropWithTheReconnectHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	_, _ = c.requireLost(t, answers, reports, "the drop")
}

func (c *stateCell) dropWithTheCallbacksHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	holdCallbacks(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	_, _ = c.requireLost(t, answers, reports, "the drop")
}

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
	c.replyArrives(t)
}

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

func callsAKeyValue(f requestForm) bool {
	return f.name == "BoundedOn" || f.name == "BoundedOnConnection"
}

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

func (c *stateCell) forceReconnectUnderTheFlush(t *testing.T) {
	conn := c.rig.at.conn
	reports := watchStatus(t, conn)
	answers := c.waitingForItsFlush(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force the connection to reconnect: %v", err)
	}
	_, _ = c.requireLost(t, answers, reports, "the ForceReconnect under its flush")
	c.rig.hold.Release()
	c.rig.proxy.Restore()
	testwait.Receive(t, "nats.go's report of the connection back after the ForceReconnect", reports.back)
}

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

func (c *stateCell) contextEndsFirst(t *testing.T) {
	ctx, cancel := context.WithCancel(c.own)
	defer cancel()
	confirmed := make(chan struct{})
	SetReplyWaitBegins(t, c.rig.client, sync.OnceFunc(func() { close(confirmed) }))
	answers := c.waitingForItsReply(t, ctx)
	switch {
	case c.form.rooms || !bool(c.form.flush):
	case c.form.unowned:
		c.awaitReplyWait(t, answers)
	default:
		awaitBefore(t, answers, confirmed, "the client to confirm the request's send")
	}
	cancel()
	got := testwait.Receive(t, "the answer of the request whose caller's context ended", answers)
	if !errors.Is(got.err, context.Canceled) || errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request through %s whose caller's context ended answered %q, %v; want context.Canceled and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if c.own.Err() != nil {
		t.Fatalf("the request through %s answered %v only once its own deadline had ended, want it at its caller's cancel", c.form.name, got.err)
	}
}
