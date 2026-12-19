package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stateRig is a cell's client, through three relays that each play a part of their own in the
// cell's event: the reply hold the client dials (testnats.ReplyHold), which withholds the reply to
// a request on stateSubject and the PONG of its flush, drops the connection, and refuses every
// reconnect until Restore (Cut); a proxy behind it (testnats.Proxy), whose Freeze holds the
// handshake of each connection made from then on while it leaves the one in use open, so the
// reconnect or the replacement that follows a drop, a ForceReconnect or a close waits, and whose
// Withhold holds back a send; and a relay nearest the server (testnats.UnansweredRelay), which
// counts the sends of stateSubject. at is the bucket's handle on the client's connection, room,
// for Rooms.Request's cells, the responder to roomStateSubject, and url the server's address, which
// a responder of a cell's own dials straight (replyAlreadyQueued).
type stateRig struct {
	client *Client
	hold   *testnats.ReplyHold
	proxy  *testnats.Proxy
	sends  *testnats.UnansweredRelay
	at     stateHandle
	room   *roomResponder
	url    string
}

// stateHandle is a connection, a JetStream context on it, and the bucket's handle opened through
// that context, and, for Rooms.Request's cells, a Rooms on the client. The context's MaxWait is
// what the test binary's deadline leaves less ownWaitSpare, so a KV call that takes no context of
// its own waits until its caller's context ends, never until a wait of nats.go's.
type stateHandle struct {
	conn  *nats.Conn
	js    nats.JetStreamContext
	kv    KeyValue
	rooms *Rooms
}

// newStateRig connects a client to the server at url through the relays and opens the bucket on
// the client's connection with stateKey holding stateValue. While the test's give-up is still
// ahead, the client's request wait (WithRequestWait) and start hang guard are the time left to
// that give-up (answered).
func newStateRig(t *testing.T, url string) *stateRig {
	t.Helper()
	sends := testnats.StartUnansweredRelayOn(t, url, stateSubject)
	proxy := testnats.StartProxy(t, sends.URL())
	hold := testnats.StartReplyHold(t, proxy.URL())
	client, err := Connect([]string{hold.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect through the relays: %v", err)
	}
	t.Cleanup(client.Close)
	// Cleanups run last-registered first, so a held link is let go before the client's Close,
	// which waits for nats.go's connection lock, which a held handshake holds.
	t.Cleanup(proxy.Restore)
	t.Cleanup(hold.Restore)
	conn := client.Connection()
	js, err := conn.JetStream(nats.MaxWait(testwait.Remaining(t, ownWaitSpare)))
	if err != nil {
		t.Fatalf("open JetStream on the client's connection: %v", err)
	}
	kv, err := EnsureKeyValue(testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: stateBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(stateKey, []byte(stateValue)); err != nil {
		t.Fatalf("write the key every cell reads: %v", err)
	}
	return &stateRig{client: client, hold: hold, proxy: proxy, sends: sends, at: stateHandle{conn: conn, js: js, kv: kv}, url: url}
}

// openRooms readies the rig for Rooms.Request's cells: a Rooms on the rig's client (NewRooms),
// apart from which the client stops in its own stop's cell, and a responder to roomStateSubject
// straight on the server at url (roomResponder).
func (r *stateRig) openRooms(t *testing.T, url string) {
	t.Helper()
	rooms, err := NewRooms(r.client, [][]byte{make([]byte, 32)})
	if err != nil {
		t.Fatalf("make the rooms on the client: %v", err)
	}
	r.at.rooms, r.room = rooms, respondToRooms(t, url, rooms)
}

// roomResponder answers each query on roomStateSubject at once with stateValue, sealed for its
// reply address, from a connection of its own straight to the server, so no relay of the rig's
// stands between it and the server: the reply hold withholds its reply on the client's side. It
// keeps the first query (first), whose reply address a cell sends the reply to again once the
// request's connection is back (again).
type roomResponder struct {
	rooms *Rooms
	conn  *nats.Conn
	first chan *nats.Msg
}

// respondToRooms subscribes the responder to roomStateSubject, the subscription flushed before it
// returns, so a query sent after it is answered.
func respondToRooms(t *testing.T, url string, rooms *Rooms) *roomResponder {
	t.Helper()
	responder := &roomResponder{rooms: rooms, conn: testnats.Connect(t, url), first: make(chan *nats.Msg, 1)}
	if _, err := responder.conn.Subscribe(roomStateSubject, func(query *nats.Msg) {
		select {
		case responder.first <- query:
		default:
		}
		_ = query.Respond(SealRoomForTest(rooms, query.Reply, []byte(stateValue)))
	}); err != nil {
		t.Fatalf("subscribe the responder to %s: %v", roomStateSubject, err)
	}
	if err := responder.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
	return responder
}

// again sends the reply to the responder's first query once more, as a responder whose first reply
// the connection's drop lost would, and flushes it, so the server has taken it before again
// returns.
func (r *roomResponder) again(t *testing.T) {
	t.Helper()
	query := testwait.Receive(t, "the responder's first query", r.first)
	if err := r.conn.Publish(query.Reply, SealRoomForTest(r.rooms, query.Reply, []byte(stateValue))); err != nil {
		t.Fatalf("send the reply again: %v", err)
	}
	if err := r.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the reply sent again: %v", err)
	}
}

// subject is what the cell's request asks on: roomStateSubject for Rooms.Request, and stateSubject
// for every form of the first column.
func (c *stateCell) subject() string {
	if c.form.rooms {
		return roomStateSubject
	}
	return stateSubject
}

// stateCell is one cell: the rig, the form, and own, the context of the request's own deadline.
type stateCell struct {
	rig  *stateRig
	form requestForm
	own  context.Context
}

// stateAnswer is what a cell's request answered.
type stateAnswer struct {
	value []byte
	err   error
}

// ask makes the cell's request under ctx on handle on, on a goroutine of its own, and returns where
// its answer comes.
func (c *stateCell) ask(ctx context.Context, on stateHandle) <-chan stateAnswer {
	answers := make(chan stateAnswer, 1)
	go func() {
		value, err := c.form.ask(ctx, c.rig.client, on)
		answers <- stateAnswer{value: value, err: err}
	}()
	return answers
}

// waitingForItsReply makes the cell's request under ctx with its reply withheld
// (testnats.ReplyHold.Hold), and returns where its answer comes once the request waits for that
// reply: the hold has withheld it and, for a form that flushes, forwarded its flush's PONG, so the
// request is past its publish and its flush (requireLostAtTheDrop's order).
func (c *stateCell) waitingForItsReply(t *testing.T, ctx context.Context) <-chan stateAnswer {
	t.Helper()
	held := c.rig.hold.Hold(c.subject())
	answers := c.ask(ctx, c.rig.at)
	awaitBefore(t, answers, held.Withheld(), "the hold to withhold the request's reply")
	if c.form.flush {
		awaitBefore(t, answers, held.Flushed(), "the hold to forward the PONG of the request's flush")
	}
	return answers
}

// awaitBefore waits for event, and fails the cell should the request answer first. The event is
// read first at each look, since a select chooses at random among the cases that are ready: an
// answer that comes once the event has come is the next step's to read.
func awaitBefore(t *testing.T, answers <-chan stateAnswer, event <-chan struct{}, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		select {
		case <-event:
			return "it came", true
		default:
		}
		select {
		case got := <-answers:
			t.Fatalf("the request answered %q, %v before %s", got.value, got.err, what)
		default:
		}
		return "it has not come", false
	})
}

// requireLost reads the request's answer at event (answerAtEvent) and requires the loss,
// ErrRequestLostWithConnection, read while the request's own deadline still runs and before nats.go
// reported the connection back (statusReports.reconnected). It logs the answer's time after
// nats.go's report of the connection lost. The returned time and already-checked error are optional
// diagnostics for cells that also inspect the replacement or the close.
func (c *stateCell) requireLost(t *testing.T, answers <-chan stateAnswer, reports statusReports, event string) (time.Time, error) {
	t.Helper()
	got := c.answerAtEvent(t, answers, event)
	at := time.Now()
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request through %s answered %q, %v at %s, %s; want ErrRequestLostWithConnection", c.form.name, got.value, got.err, event, deadlineState(c.own))
	}
	if c.own.Err() != nil {
		t.Fatalf("the request through %s answered %v at %s only once its own deadline had ended, want the loss before it", c.form.name, got.err, event)
	}
	if reports.reconnected() {
		t.Fatalf("the request through %s answered %v at %s only once nats.go had reported the connection back, want the loss while the reconnect is held", c.form.name, got.err, event)
	}
	t.Logf("the request through %s answered at %s %s, its own deadline still running and nats.go not yet reporting the connection back: %v", c.form.name, event, reports.after(t, at), got.err)
	return at, got.err
}

// answerAtEvent reads the request's answer at event, which the cell's holds keep the reconnect or
// the replacement from. Should the request's own deadline end first, it lets every hold of the
// rig go (Restore) and only then waits for the answer: a form whose answer waits for nats.go's
// connection lock, which a held reconnect attempt keeps (heldAttempts), answers even the end of its
// own deadline only once that attempt ends, and a cell ends at its request's own deadline, never at
// the test's give-up, so the cells after it keep their shares.
func (c *stateCell) answerAtEvent(t *testing.T, answers <-chan stateAnswer, event string) stateAnswer {
	t.Helper()
	var got stateAnswer
	answered := testwait.Until(t, fmt.Sprintf("the answer of the request through %s at %s (want the loss), or the end of its own deadline", c.form.name, event), func() (bool, bool) {
		select {
		case got = <-answers:
			return true, true
		default:
		}
		return false, c.own.Err() != nil
	})
	if answered {
		return got
	}
	c.rig.proxy.Restore()
	c.rig.hold.Restore()
	return testwait.Receive(t, fmt.Sprintf("the answer of the request through %s at %s, once its own deadline had ended and the rig let the connection back", c.form.name, event), answers)
}

// holdCallbacks holds nats.go's callback goroutine for conn from its next disconnect callback until
// the cell ends. nats.go runs every callback of a connection on that one goroutine, one after
// another, so the client's disconnect callback, which the hold wraps and runs once let go, and each
// callback queued behind it (the reconnect's, the close's) wait until then, as
// TestALifeEndsAtTheDropWhileNatsGosCallbacksAreHeld holds them. The release is registered after
// the rig's cleanups, so it runs before the client's Close.
func holdCallbacks(t *testing.T, conn *nats.Conn) {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	disconnected := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
		<-release
		if disconnected != nil {
			disconnected(nc, err)
		}
	})
}

// heldAttempts has the proxy hold the handshake of each connection made from now on (Freeze), and
// gives the client's connection a connect timeout of the test's own (testnats.OwnConnectTimeout),
// so a reconnect attempt the freeze holds ends only when the cell restores the proxy. nats.go
// counts a reconnect (Stats().Reconnects) as soon as an attempt's dial connects, before its
// handshake, and holds its connection lock from before that dial to the handshake's end. So the
// held attempt's count can be read only once the cell lets the handshake through, after it has the
// answer, and a request that ends only at the reconnect cannot end before; under the client's own
// connect timeout (5 s) the attempt would end there, and its count would read as the reconnect.
func (c *stateCell) heldAttempts(t *testing.T) {
	t.Helper()
	testnats.OwnConnectTimeout(t, c.rig.at.conn)
	c.rig.proxy.Freeze()
}
