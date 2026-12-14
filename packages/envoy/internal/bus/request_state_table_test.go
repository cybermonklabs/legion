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

// The bucket, key and value every cell of TestEachRequestFormAnswersEachConnectionEvent asks for,
// and stateSubject, the request each form of the table's first column sends for it: the direct get
// of the key's newest value, which a KV read sends (KeyValue.Get). Every such form asks this one
// question, each by its own route, so one reply hold, one count of sends and one reply serve every
// cell. roomStateSubject is the room subject Rooms.Request's cells ask on, whose responder answers
// stateValue (roomResponder).
const (
	stateBucket      = "envoy_state_table"
	stateKey         = "key"
	stateValue       = "the stored value"
	stateSubject     = "$JS.API.DIRECT.GET.KV_" + stateBucket + ".$KV." + stateBucket + "." + stateKey
	roomStateSubject = RoomSubjectPrefix + "state-table.query"
)

// TestEachRequestFormAnswersEachConnectionEvent is the request's state table: a
// subtest, <form>/<event>, for each cell of the table, the answer each form that a listener or a
// relay sends a NATS request through gives at each event of the request's connection, and the
// answer of Rooms.Request, the table's second column, which keeps its wait across a drop.
//
// A cell decides the answer and an order, never a time. A loss is ErrRequestLostWithConnection,
// read while the request's own deadline still runs and before nats.go reports the connection back.
// A cell of a drop, a ForceReconnect or a close holds the reconnect, or the replacement, until it
// has the answer or the request's own deadline has ended (answerAtEvent), so a request that fails
// only once the connection is back fails the cell with that deadline's end. Each loss logs its
// time after nats.go's report of the connection lost, to a status listener the cell registered
// before the event (statusReports), and a replacement's after the client's report of its new
// connection too, for a check that bounds the bus's part; the cells bound neither.
//
// The cells run one after another, on the test's NATS account (testnats.URL), each on a client and
// relays of its own: none runs beside another, and each opens the bucket the one before it left,
// holding the same value. Each gives its request a deadline of its own (stateCell.own): an even
// share, among the cells still to run, of what the test binary's deadline leaves less ownWaitSpare
// (testwait.Remaining). So that deadline ends before the cell's own waits give up, and the binary's
// deadline holds every cell, one whose request waits its deadline out among them; the share a cell
// that answers at once leaves goes to the cells after it.
func TestEachRequestFormAnswersEachConnectionEvent(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	forms, events := stateForms(), stateEvents()
	left := 0
	for _, form := range forms {
		for _, event := range events {
			if event.cell(form) != nil {
				left++
			}
		}
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			for _, event := range events {
				run := event.cell(form)
				if run == nil {
					continue
				}
				t.Run(event.name, func(t *testing.T) {
					share := testwait.Remaining(t, ownWaitSpare) / time.Duration(left)
					left--
					rig := newStateRig(t, url)
					if form.rooms {
						rig.openRooms(t, url)
					}
					own, cancel := context.WithTimeout(context.Background(), share)
					defer cancel()
					run(&stateCell{rig: rig, form: form, own: own}, t)
				})
			}
		})
	}
}

// requestForm is one form a request takes: its name, whether its send flushes behind its publish
// (publishConfirmed), whether it goes out on a handle its caller holds (a bucket's handle, a
// JetStream context, a connection) rather than on the client's connection as it begins, whether
// it is the form for a connection no client owns (RequestConfirmedOnConn), whether it is
// Rooms.Request, the table's second column, ask, the form's request for stateKey's value under
// ctx, on the handle on where the form takes one, or for Rooms.Request the reply of
// roomStateSubject's responder, and call, the form's request on any subject, for a form a client
// builds itself whose reply wait the client's replyWaitBegins seam holds (replyAlreadyQueued).
type requestForm struct {
	name     string
	flush    flushes
	onHandle bool
	unowned  bool
	rooms    bool
	ask      func(ctx context.Context, client *Client, on stateHandle) ([]byte, error)
	call     func(ctx context.Context, client *Client, subject string) (*nats.Msg, error)
}

// stateForms is the table's forms: the core request on a reply inbox of its own (requestConfirmed,
// every session consumer call's and stored-message read's), the same request on a connection no
// client owns (RequestConfirmedOnConn, the operator's records copy's and the key list's of a
// KeyValue no client owns), made on the handle's connection with no client of its own to read, the
// core request on a channel inbox (RequestCore, the connection probe's), a KV call waited for
// through BoundedOn and one through BoundedOnConnection (roles.Buckets' reads), a JetStream request
// handed its context (RequestOnConnection, Client.TakeoverRecords' and HandoverSuccessors'), and
// Rooms.Request, whose first reply its callback takes.
func stateForms() []requestForm {
	return []requestForm{
		{name: "requestConfirmed", flush: withFlush, ask: func(ctx context.Context, client *Client, _ stateHandle) ([]byte, error) {
			reply, err := client.requestConfirmed(ctx, stateSubject, nil)
			if err != nil {
				return nil, err
			}
			return reply.Data, nil
		}, call: func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
			return client.requestConfirmed(ctx, subject, []byte("{}"))
		}},
		{name: "RequestConfirmedOnConn", flush: withFlush, onHandle: true, unowned: true, ask: func(ctx context.Context, _ *Client, on stateHandle) ([]byte, error) {
			reply, err := RequestConfirmedOnConn(ctx, on.conn, stateSubject, nil)
			if err != nil {
				return nil, err
			}
			return reply.Data, nil
		}},
		{name: "RequestCore", flush: withFlush, ask: func(ctx context.Context, client *Client, _ stateHandle) ([]byte, error) {
			reply, err := client.RequestCore(ctx, stateSubject, nats.NewInbox(), nil)
			if err != nil {
				return nil, err
			}
			return reply.Data, nil
		}, call: func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
			return client.RequestCore(ctx, subject, client.Connection().NewInbox(), probeHeader)
		}},
		{name: "BoundedOn", flush: noFlush, onHandle: true, ask: func(ctx context.Context, _ *Client, on stateHandle) ([]byte, error) {
			entry, _, err := BoundedOn(ctx, on.kv, func() (nats.KeyValueEntry, error) { return on.kv.Get(stateKey) })
			if err != nil {
				return nil, err
			}
			return entry.Value(), nil
		}},
		{name: "BoundedOnConnection", flush: noFlush, onHandle: true, ask: func(ctx context.Context, client *Client, on stateHandle) ([]byte, error) {
			entry, _, err := BoundedOnConnection(ctx, client, func() (nats.KeyValueEntry, error) { return on.kv.Get(stateKey) })
			if err != nil {
				return nil, err
			}
			return entry.Value(), nil
		}},
		{name: "RequestOnConnection", flush: noFlush, onHandle: true, ask: func(ctx context.Context, client *Client, on stateHandle) ([]byte, error) {
			message, err := RequestOnConnection(ctx, client, func(ctx context.Context) (*nats.RawStreamMsg, error) {
				return on.js.GetLastMsg("KV_"+stateBucket, "$KV."+stateBucket+"."+stateKey, nats.DirectGet(), nats.Context(ctx))
			})
			if err != nil {
				return nil, err
			}
			return message.Data, nil
		}},
		{name: "Rooms.Request", flush: withFlush, rooms: true, ask: func(ctx context.Context, _ *Client, on stateHandle) ([]byte, error) {
			var value []byte
			_, err := on.rooms.Request(ctx, roomStateSubject, []byte("query"), RoomQueueBound{Messages: 8, Bytes: 1 << 20}, func(reply RoomMessage) bool {
				value = reply.Data
				return true
			})
			if err != nil {
				return nil, err
			}
			return value, nil
		}},
	}
}

// connectionEvent is one row of the table: its name, of, which forms of the first column it is a
// cell of (nil for every one of them), run, the first column's cell, and rooms, Rooms.Request's
// cell, nil where Rooms.Request is no cell of the row.
type connectionEvent struct {
	name  string
	of    func(requestForm) bool
	run   func(*stateCell, *testing.T)
	rooms func(*stateCell, *testing.T)
}

// cell is the row's cell of form, nil when form is no cell of it.
func (e connectionEvent) cell(form requestForm) func(*stateCell, *testing.T) {
	if form.rooms {
		return e.rooms
	}
	if e.of != nil && !e.of(form) {
		return nil
	}
	return e.run
}

// stateEvents is the table's rows, in its order. Rooms.Request's cells of a drop that the
// connection reconnects from in place - a drop held and one with the callbacks held, a reconnect in
// place, a ForceReconnect and a drop that failed its flush - each take a reply sent after the
// reconnect (roomsTakeTheReplyAfterTheReconnect); its cells of a reply, a replacement, a close
// and a caller's end are the first column's.
func stateEvents() []connectionEvent {
	return []connectionEvent{
		{name: "the reply arrives before any event", run: (*stateCell).replyArrives, rooms: (*stateCell).replyArrives},
		// Only requestConfirmed and RequestCore are cells of this row: the cell holds the request as
		// its reply wait begins, at the client's replyWaitBegins seam, which no other form runs.
		{name: "reply_already_queued_when_connection_is_lost", of: func(f requestForm) bool { return f.call != nil }, run: (*stateCell).replyAlreadyQueued},
		{name: "a drop that loses the reply, the reconnect held", run: (*stateCell).dropWithTheReconnectHeld, rooms: (*stateCell).roomsDropWithTheReconnectHeld},
		{name: "a drop that loses the reply, the reconnect and nats.go's callbacks held", run: (*stateCell).dropWithTheCallbacksHeld, rooms: (*stateCell).roomsDropWithTheCallbacksHeld},
		{name: "a reconnect in place after the reply was sent", run: (*stateCell).reconnectInPlace, rooms: (*stateCell).roomsReconnectInPlace},
		{name: "ForceReconnect", run: (*stateCell).forceReconnect, rooms: (*stateCell).roomsForceReconnect},
		{name: "a replacement", run: (*stateCell).replacement, rooms: (*stateCell).replacement},
		{name: "a close of a running client's connection", run: (*stateCell).closeOfARunningClientsConnection, rooms: (*stateCell).closeOfARunningClientsConnection},
		// The form for a connection no client owns is no cell of this row: it has no client whose
		// stop it could tell from a close, so the client's stop is to it a close of its
		// connection, the row above, and its loss.
		{name: "the client's own stop, the request cut off and one made after it", of: func(f requestForm) bool { return !f.unowned }, run: (*stateCell).ownStop, rooms: (*stateCell).roomsOwnStop},
		// requestConfirmed, RequestCore and Rooms.Request are no cells of this row. Each takes the
		// client's connection as it begins (watchConnection) and goes out on it, so no request of
		// theirs is made on a handle of a connection the client has replaced; the one moment one
		// could be, a replacement landed between the watch's read of the connection and the reply
		// inbox's subscribe, no rig of main's lands a replacement in, and this step adds no
		// product hook. Nor is the form for a connection no client owns: it has no client whose
		// connection it could find still connected, and a close of the connection it was handed
		// is its loss.
		{name: "a close answer read in the request's own run, the connection still connected", of: func(f requestForm) bool { return f.onHandle && !f.unowned }, run: (*stateCell).closeAnswerInTheRequestsOwnRun},
		// BoundedOn, BoundedOnConnection and RequestOnConnection are no cells of this row: none of
		// them sends a confirmed publish (publishConfirmed), so none has a flush a drop can fail.
		// Each sends its request with nats.go's own publish, which flushes nothing, and then waits
		// for the reply, so a drop meets it in that wait, which the drop rows above hold.
		{name: "the flush of the confirmed publish failed by a drop", of: func(f requestForm) bool { return bool(f.flush) }, run: (*stateCell).flushFailedByADrop, rooms: (*stateCell).roomsFlushFailedByADrop},
		{name: "a request made while the connection is down", run: (*stateCell).madeWhileDown, rooms: (*stateCell).roomsMadeWhileDown},
		{name: "the caller's context ends first", run: (*stateCell).contextEndsFirst, rooms: (*stateCell).contextEndsFirst},
	}
}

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

// newStateRig connects a client to the server at url through the relays, and opens the bucket on
// the client's connection with stateKey holding stateValue.
func newStateRig(t *testing.T, url string) *stateRig {
	t.Helper()
	sends := testnats.StartUnansweredRelayOn(t, url, stateSubject)
	proxy := testnats.StartProxy(t, sends.URL())
	hold := testnats.StartReplyHold(t, proxy.URL())
	client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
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
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: stateBucket, Storage: nats.MemoryStorage})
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
	if err := responder.Flush(); err != nil {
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
	if err := responder.Flush(); err != nil {
		t.Fatalf("control: flush responder reply: %v", err)
	}
	if err := conn.Flush(); err != nil {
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

// watchReplacement returns where the time comes at which the client reports, by a connection event
// (ConnectionChanged), a connection connected and installed in place of old.
func watchReplacement(t *testing.T, client *Client, old *nats.Conn) <-chan time.Time {
	t.Helper()
	replaced := make(chan time.Time, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			// The channel is taken before the connection is read, so an install between the two
			// closes it.
			changed := client.ConnectionChanged()
			if conn := client.ConnectedConn(); conn != nil && conn != old {
				replaced <- time.Now()
				return
			}
			select {
			case <-changed:
			case <-done:
				return
			}
		}
	}()
	return replaced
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
// reconnect. The answer is nats.ErrConnectionClosed, not the loss (closedNotLost).
func (c *stateCell) closeAnswerInTheRequestsOwnRun(t *testing.T) {
	old := c.rig.at
	c.rig.client.Sever()
	replacement := testwait.Until(t, "the client to install the connection that replaced the one it severed", func() (*nats.Conn, bool) {
		conn := c.rig.client.ConnectedConn()
		return conn, conn != nil && conn != old.conn
	})
	reconnects := replacement.Stats().Reconnects
	got := testwait.Receive(t, "the answer of the request on a handle of the replaced connection", c.ask(c.own, old))
	if !closedNotLost(got.err) {
		t.Fatalf("the request through %s on a handle of the connection the client replaced answered %q, %v; want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", c.form.name, got.value, got.err)
	}
	if c.rig.client.ConnectedConn() != replacement || replacement.Stats().Reconnects != reconnects {
		t.Fatal("the client's connection did not stay the one connection, connected, with its reconnect count unmoved, while the request ran")
	}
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
// handshake through, and the request takes the reply sent after the reconnect in place (R10).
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

// statusReports is what nats.go reports of one connection to a status listener a cell registers
// before its event (watchStatus), as a goroutine parked on that listener reads it: lost, its first
// report of the connection lost (reconnecting, disconnected or closed), and back, closed at its
// first report of the connection connected after that. nats.go sends each report from inside its
// own status change, before it runs a callback of it, so a report the connection's callbacks have
// not heard of yet still comes, and back says the reconnect came before whatever reads it
// afterwards.
type statusReports struct {
	lost <-chan lossReport
	back chan struct{}
}

// lossReport is nats.go's first report of a connection lost (watchStatus): the status it reported,
// and when the goroutine parked on the listener read it.
type lossReport struct {
	status nats.Status
	at     time.Time
}

// watchStatus registers a status listener on conn and starts the goroutine that reads it
// (statusReports). The listener is removed at the test's end.
func watchStatus(t *testing.T, conn *nats.Conn) statusReports {
	t.Helper()
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED, nats.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	lost := make(chan lossReport, 1)
	back := make(chan struct{})
	go func() {
		dropped := false
		for status := range reports {
			switch {
			case status == nats.CONNECTED:
				if dropped {
					close(back)
					return
				}
			case !dropped:
				dropped = true
				lost <- lossReport{status: status, at: time.Now()}
			}
		}
	}()
	return statusReports{lost: lost, back: back}
}

// reconnected reports whether nats.go has reported the connection back.
func (r statusReports) reconnected() bool {
	select {
	case <-r.back:
		return true
	default:
		return false
	}
}

// after says how long after nats.go's report of the connection lost answeredAt was, negative when
// the answer was read first, and what nats.go reported. It fails the test when nats.go reported no
// loss by the test's deadline.
func (r statusReports) after(t *testing.T, answeredAt time.Time) string {
	t.Helper()
	report := testwait.Receive(t, "nats.go's report of the connection lost", r.lost)
	return fmt.Sprintf("%s after nats.go reported the connection %s", answeredAt.Sub(report.at), report.status)
}

// deadlineState says, for a failure line, whether own, a request's own deadline, had ended.
func deadlineState(own context.Context) string {
	if own.Err() != nil {
		return "its own deadline ended"
	}
	return "its own deadline still running"
}

// contextRead is ctx, and a channel closed the first time anything reads it: its deadline, its
// end, its error or a value. A request reads its context before it does anything else, so the
// close says the request has begun.
func contextRead(ctx context.Context) (context.Context, <-chan struct{}) {
	read := make(chan struct{})
	return readReportingContext{Context: ctx, report: sync.OnceFunc(func() { close(read) })}, read
}

// readReportingContext is contextRead's context.
type readReportingContext struct {
	context.Context
	report func()
}

func (c readReportingContext) Deadline() (time.Time, bool) {
	c.report()
	return c.Context.Deadline()
}

func (c readReportingContext) Done() <-chan struct{} {
	c.report()
	return c.Context.Done()
}

func (c readReportingContext) Err() error {
	c.report()
	return c.Context.Err()
}

func (c readReportingContext) Value(key any) any {
	c.report()
	return c.Context.Value(key)
}
