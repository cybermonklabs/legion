package bus

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
// cells still to run: a loaded runner can take a correct cell past such a share, and a cell whose
// request waits its deadline out fails the test at that cell, naming it, whatever the cells after
// it are left.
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
					own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, ownWaitSpare))
					defer cancel()
					run(&stateCell{rig: rig, form: form, own: own}, t)
				})
			}
		})
	}
}

type requestForm struct {
	name     string
	flush    flushes
	onHandle bool
	unowned  bool
	rooms    bool
	ask      func(ctx context.Context, client *Client, on stateHandle) ([]byte, error)
	call     func(ctx context.Context, client *Client, subject string) (*nats.Msg, error)
}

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

type connectionEvent struct {
	name  string
	of    func(requestForm) bool
	run   func(*stateCell, *testing.T)
	rooms func(*stateCell, *testing.T)
}

func (e connectionEvent) cell(form requestForm) func(*stateCell, *testing.T) {
	if form.rooms {
		return e.rooms
	}
	if e.of != nil && !e.of(form) {
		return nil
	}
	return e.run
}

func stateEvents() []connectionEvent {
	return []connectionEvent{
		{name: "the reply arrives before any event", run: (*stateCell).replyArrives, rooms: (*stateCell).replyArrives},
		{name: "reply_already_queued_when_connection_is_lost", of: func(f requestForm) bool { return f.call != nil }, run: (*stateCell).replyAlreadyQueued},
		{name: "a drop that loses the reply, the reconnect held", run: (*stateCell).dropWithTheReconnectHeld, rooms: (*stateCell).roomsDropWithTheReconnectHeld},
		{name: "a drop that loses the reply, the reconnect and nats.go's callbacks held", run: (*stateCell).dropWithTheCallbacksHeld, rooms: (*stateCell).roomsDropWithTheCallbacksHeld},
		{name: "a reconnect in place after the reply was sent", run: (*stateCell).reconnectInPlace, rooms: (*stateCell).roomsReconnectInPlace},
		{name: "ForceReconnect", run: (*stateCell).forceReconnect, rooms: (*stateCell).roomsForceReconnect},
		{name: "a replacement", run: (*stateCell).replacement, rooms: (*stateCell).replacement},
		{name: "a close of a running client's connection", run: (*stateCell).closeOfARunningClientsConnection, rooms: (*stateCell).closeOfARunningClientsConnection},
		{name: "the client's own stop, the request cut off and one made after it", of: func(f requestForm) bool { return !f.unowned }, run: (*stateCell).ownStop, rooms: (*stateCell).roomsOwnStop},
		{name: "a close answer read in the request's own run, the connection still connected", of: func(f requestForm) bool { return f.onHandle && !f.unowned }, run: (*stateCell).closeAnswerInTheRequestsOwnRun},
		{name: "the flush of the confirmed publish failed by a drop", of: func(f requestForm) bool { return bool(f.flush) }, run: (*stateCell).flushFailedByADrop, rooms: (*stateCell).roomsFlushFailedByADrop},
		{name: "a request made while the connection is down", run: (*stateCell).madeWhileDown, rooms: (*stateCell).roomsMadeWhileDown},
		{name: "the caller's context ends first", run: (*stateCell).contextEndsFirst, rooms: (*stateCell).contextEndsFirst},
	}
}
