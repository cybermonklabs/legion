package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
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

func (c *stateCell) roomsDropWithTheCallbacksHeld(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	holdCallbacks(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.rig.hold.Cut()
	defer c.rig.hold.Restore()
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the drop", c.rig.hold.Restore)
}

func (c *stateCell) roomsReconnectInPlace(t *testing.T) {
	reports := watchStatus(t, c.rig.at.conn)
	answers := c.waitingForItsReply(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	c.rig.hold.Drop()
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the drop before the reconnect in place", c.rig.proxy.Restore)
}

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

func (c *stateCell) roomsForceReconnectUnderTheFlush(t *testing.T) {
	conn := c.rig.at.conn
	reports := watchStatus(t, conn)
	answers := c.waitingForItsFlush(t, c.own)
	c.heldAttempts(t)
	defer c.rig.proxy.Restore()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force the connection to reconnect: %v", err)
	}
	c.roomsTakeTheReplyAfterTheReconnect(t, answers, reports, "the ForceReconnect under its flush", func() {
		c.rig.hold.Release()
		c.rig.proxy.Restore()
	})
}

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
