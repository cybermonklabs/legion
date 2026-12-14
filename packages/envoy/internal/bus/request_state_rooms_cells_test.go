package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// roomsTakeTheReplyAfterTheReconnect is how a cell of Rooms.Request decides that the request's
// wait went on across an event its connection reconnects from in place, which is the request's
// answer there: the request has not answered when nats.go reports the connection lost
// (statusReports.lost), the cell lets the connection back (letBack), nats.go reports it back,
// reconnected in place, with the reply subscription resent, and the responder sends its reply
// again (roomResponder.again). The answer is that reply, which a wait the event had ended could
// not take. Were no reply sent, the wait would go on to its caller's context, which the row of the
// caller's end holds.
func (c *stateCell) roomsTakeTheReplyAfterTheReconnect(t *testing.T, answers <-chan stateAnswer, reports statusReports, event string, letBack func()) {
	t.Helper()
	conn := c.rig.at.conn
	report := testwait.Until(t, "nats.go's report of the connection lost at "+event, func() (lossReport, bool) {
		select {
		case report := <-reports.lost:
			return report, true
		default:
		}
		select {
		case got := <-answers:
			t.Fatalf("the request through %s answered %q, %v at %s before nats.go reported the connection lost", c.form.name, got.value, got.err, event)
		default:
		}
		return lossReport{}, false
	})
	letBack()
	awaitBefore(t, answers, reports.back, "nats.go's report of the connection back after "+event)
	if got := c.rig.client.Connection(); got != conn {
		t.Fatalf("the client's connection is %p once nats.go reported it back, want %p, the one the request went out on, reconnected in place", got, conn)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the reconnected connection, behind the reply subscription nats.go resent: %v", err)
	}
	c.rig.hold.Release()
	c.rig.room.again(t)
	got := testwait.Receive(t, "the answer of the request once the reply was sent again after "+event, answers)
	if got.err != nil || string(got.value) != stateValue {
		t.Fatalf("the request through %s answered %q, %v after %s and the reconnect; want the reply sent after the reconnect, %q, its wait going on", c.form.name, got.value, got.err, event, stateValue)
	}
	t.Logf("the request through %s took the reply sent after %s, which nats.go reported as %s, and the reconnect in place", c.form.name, event, report.status)
}

// roomsDropWithTheReconnectHeld: the request waits for its withheld reply, and the hold drops the
// connection and refuses every reconnect (Cut). Once nats.go has reported the drop and the client
// its disconnect, which the request's wait reads too, the hold lets the connection back, and the
// request takes the reply sent after the reconnect (roomsTakeTheReplyAfterTheReconnect).
func (c *stateCell) roomsDropWithTheReconnectHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	disconnected := c.rig.client.ConnectionChanged()
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the drop", func() {
		awaitBefore(t, answers, disconnected, "the client's report of the drop")
		c.rig.hold.Restore()
	})
}

// roomsDropWithTheCallbacksHeld is roomsDropWithTheReconnectHeld with nats.go's callback goroutine
// held from the drop's disconnect callback on (holdCallbacks), so no callback of the drop or of the
// reconnect reaches the client before the answer: nats.go resends the reply subscription itself.
func (c *stateCell) roomsDropWithTheCallbacksHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	holdCallbacks(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the drop", c.rig.hold.Restore)
}

// roomsReconnectInPlace: the request waits for its withheld reply, the proxy holds the handshake of
// each connection made from then on (heldAttempts), and the hold drops the connection, which
// nats.go dials again through the hold. Once nats.go has reported the drop, the proxy lets the
// handshake through, and the request takes the reply sent after the reconnect in place.
func (c *stateCell) roomsReconnectInPlace(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	c.rig.hold.Drop()
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the drop before the reconnect in place", c.rig.proxy.Restore)
}

// roomsForceReconnect: the request waits for its withheld reply, the proxy holds the handshake of
// each connection made from then on (heldAttempts), and the connection's ForceReconnect drops it.
// Once nats.go has reported the drop, the hold lets go of the replies it held and the proxy of the
// handshake, and the request takes the reply sent after the reconnect.
func (c *stateCell) roomsForceReconnect(t *testing.T) {
	conn := c.rig.at.conn
	reports := watchStatus(t, conn)
	answers := c.waitingForItsReply(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force the connection to reconnect: %v", err)
	}
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the ForceReconnect", func() {
		c.rig.hold.Release()
		c.rig.proxy.Restore()
	})
}

// roomsFlushFailedByADrop: the hold withholds both the reply to the request and the PONG of the
// flush of its confirmed publish (HoldFlush), so the request waits in that flush, and then drops
// the connection and refuses every reconnect (Cut), which fails the flush. The request takes that
// as a drop: once nats.go has reported it, the hold lets the connection back, and the request
// takes the reply sent after the reconnect.
func (c *stateCell) roomsFlushFailedByADrop(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	c.rig.hold.Hold(roomStateSubject)
	flush := c.rig.hold.HoldFlush(roomStateSubject)
	answers := c.ask(c.own, c.rig.at)
	awaitBefore(t, answers, flush.Withheld(), "the hold to withhold the PONG of the request's flush")
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the drop that failed the flush", c.rig.hold.Restore)
}

// roomsOwnStop: the request waits for its withheld reply and the client stops apart from its Rooms
// (Client.Close), which closes the connection. Once nats.go has reported the close to the
// connection's life (connLife.quit), which the request's wait reads, the request has not
// answered, and its caller cancels its context: the answer is context.Canceled and not the loss,
// the request the stop cut off waiting for its caller's context as at main. A request made on the
// stopped client answers ErrReconnecting from its check of the connection before the send
// (prepareSend), and one made once Rooms.Close has begun answers ErrRoomsClosed.
func (c *stateCell) roomsOwnStop(t *testing.T) {
	ctx, cancel := context.WithCancel(c.own)
	defer cancel()
	life := lifeOf(c.rig.at.conn)
	answers := c.waitingForItsReply(t, ctx)
	c.rig.client.Close()
	awaitBefore(t, answers, life.quit, "nats.go's report of the close the client's stop made")
	cancel()
	if got := testwait.Receive(t, "the answer of the request the client's stop cut off, once its caller's context ended", answers); !errors.Is(got.err, context.Canceled) || errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request through %s the client's stop cut off answered %q, %v once its caller's context ended; want context.Canceled and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if got := testwait.Receive(t, "the answer of a request made on the stopped client", c.ask(c.own, c.rig.at)); !errors.Is(got.err, ErrReconnecting) || !errors.Is(got.err, nats.ErrConnectionReconnecting) || errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("a request through %s made on the stopped client answered %q, %v; want ErrReconnecting with nats.ErrConnectionReconnecting, and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if err := c.rig.at.rooms.Close(); err != nil {
		t.Fatalf("close the rooms of the stopped client: %v", err)
	}
	if got := testwait.Receive(t, "the answer of a request made once Rooms.Close began", c.ask(c.own, c.rig.at)); !errors.Is(got.err, ErrRoomsClosed) {
		t.Fatalf("a request through %s made once Rooms.Close began answered %q, %v; want ErrRoomsClosed", c.form.name, got.value, got.err)
	}
}

// roomsMadeWhileDown: the hold drops the connection and refuses every reconnect (Cut), and once
// nats.go has reported the drop the request is made. It answers ErrReconnecting from its check of
// the connection before the send (prepareSend), as at main, and not the loss, and sends nothing:
// the responder has no query.
func (c *stateCell) roomsMadeWhileDown(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	testwait.Receive(t, "nats.go's report of the drop", reports.lost)
	got := testwait.Receive(t, "the answer of the request made while the connection is down", c.ask(c.own, c.rig.at))
	if !errors.Is(got.err, ErrReconnecting) || errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request through %s made while the connection was down answered %q, %v; want ErrReconnecting and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	select {
	case query := <-c.rig.room.first:
		t.Fatalf("the request through %s made while the connection was down reached the responder on %s; want nothing sent", c.form.name, query.Subject)
	default:
	}
}
