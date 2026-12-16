package bus

import (
	"context"
	"testing"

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
// holding the same value. Each gives its request a deadline of its own (stateCell.own): what the
// test binary's deadline leaves less ownWaitSpare (testwait.Remaining), read as the cell starts, so
// that deadline ends before the cell's own waits give up. It is not a share of that time among the
// cells still to run: a loaded runner can take a correct cell past such a share (a ForceReconnect
// cell read its own deadline ended at 9.79 s, under two pinned CPUs and six busy workers), and a
// cell whose request waits its deadline out fails the test at that cell, naming it, whatever the
// cells after it are left.
func TestEachRequestFormAnswersEachConnectionEvent(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	forms, events := stateForms(), stateEvents()
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			for _, event := range events {
				run := event.cell(form)
				if run == nil {
					continue
				}
				t.Run(event.name, func(t *testing.T) {
					rig := newStateRig(t, url)
					if form.rooms {
						rig.openRooms(t, url)
					}
					// No shared wait: the parent of the cell's own deadline, before the give-up.
					own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, ownWaitSpare))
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
