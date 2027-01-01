package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	stateBucket      = "envoy_state_table"
	stateKey         = "key"
	stateValue       = "the stored value"
	stateSubject     = "$JS.API.DIRECT.GET.KV_" + stateBucket + ".$KV." + stateBucket + "." + stateKey
	roomStateSubject = RoomSubjectPrefix + "state-table.query"
)

type stateRig struct {
	client *Client
	hold   *testnats.ReplyHold
	proxy  *testnats.Proxy
	sends  *testnats.UnansweredRelay
	at     stateHandle
	room   *roomResponder
	url    string
}

type stateHandle struct {
	conn  *nats.Conn
	js    nats.JetStreamContext
	kv    KeyValue
	rooms *Rooms
}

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
	t.Cleanup(proxy.Restore)
	t.Cleanup(hold.Restore)
	conn := client.Connection()
	js, err := conn.JetStream(nats.MaxWait(testwait.Remaining(t, ownWaitSpare())))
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

func (r *stateRig) openRooms(t *testing.T, url string) {
	t.Helper()
	rooms, err := NewRooms(r.client, [][]byte{make([]byte, 32)})
	if err != nil {
		t.Fatalf("make the rooms on the client: %v", err)
	}
	r.at.rooms, r.room = rooms, respondToRooms(t, url, rooms)
}

type roomResponder struct {
	rooms *Rooms
	conn  *nats.Conn
	first chan *nats.Msg
}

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
	if err := responder.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
	return responder
}

func (r *roomResponder) again(t *testing.T) {
	t.Helper()
	query := testwait.Receive(t, "the responder's first query", r.first)
	if err := r.conn.Publish(query.Reply, SealRoomForTest(r.rooms, query.Reply, []byte(stateValue))); err != nil {
		t.Fatalf("send the reply again: %v", err)
	}
	if err := r.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the reply sent again: %v", err)
	}
}

func (c *stateCell) subject() string {
	if c.form.rooms {
		return roomStateSubject
	}
	return stateSubject
}

type stateCell struct {
	rig    *stateRig
	form   requestForm
	own    context.Context
	asking atomic.Uint64
}

type stateAnswer struct {
	value []byte
	err   error
}

func (c *stateCell) ask(ctx context.Context, on stateHandle) <-chan stateAnswer {
	answers := make(chan stateAnswer, 1)
	go func() {
		c.asking.Store(goroutinetest.ID())
		value, err := c.form.ask(ctx, c.rig.client, on)
		answers <- stateAnswer{value: value, err: err}
	}()
	return answers
}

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

func (c *stateCell) waitingForItsFlush(t *testing.T, ctx context.Context) <-chan stateAnswer {
	t.Helper()
	c.rig.hold.Hold(c.subject())
	flush := c.rig.hold.HoldFlush(c.subject())
	answers := c.ask(ctx, c.rig.at)
	awaitBefore(t, answers, flush.Withheld(), "the hold to withhold the PONG of the request's flush")
	return answers
}

func (c *stateCell) awaitReplyWait(t *testing.T, answers <-chan stateAnswer) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the request's goroutine to wait for the reply in nats.go", "the request", answers, func() (string, bool) {
		trace, _ := goroutinetest.Trace(c.asking.Load())
		return trace, strings.Contains(trace, ".(*Subscription).nextMsgWithContext(")
	})
}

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

func (c *stateCell) heldAttempts(t *testing.T) {
	t.Helper()
	testnats.OwnConnectTimeout(t, c.rig.at.conn)
	c.rig.proxy.Freeze()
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
