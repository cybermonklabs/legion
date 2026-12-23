package main

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// causeWire reads, off the wire, the JetStream API requests sent in a row's account, as
// watchTakeoverWire does: a connection of the row's own subscribes every API subject, and sync
// reads the channel up to a mark. The server hands on what one connection sends in the order that
// connection sent it, and sets no order between two connections: it can answer a request, and the
// registration that sent it can return, before it hands the wire that request's copy. So a mark
// the wire's own connection publishes after a registration's answer orders only what that
// connection sent. A count that must hold every request another connection sent before the mark
// needs a mark on that connection too, supplied for that observation or kept in follows. log holds
// each subject read so far, in order, and data each one's body, at the same index.
type causeWire struct {
	conn     *natsgo.Conn
	messages chan *natsgo.Msg
	mark     string
	follows  []causeWireConn
	log      []string
	data     [][]byte
}

// causeWireConn is a connection a causeWire follows: name says which, and publish sends a mark on
// it, as takeoverWire.countAfter's publishMark does.
type causeWireConn struct {
	name    string
	publish func(mark *natsgo.Msg) error
}

// causeWireOwnMark names the mark the wire's own connection publishes.
const causeWireOwnMark = "the wire's own connection"

// subjects defaults to all JetStream API requests. A row that needs a real no-responders answer
// observes only the subjects it counts: subscribing to an absent consumer's pull subject would
// itself supply interest and suppress that answer.
func watchCauseWire(t *testing.T, url string, subjects ...string) *causeWire {
	t.Helper()
	w := &causeWire{conn: testnats.Connect(t, url), messages: make(chan *natsgo.Msg, 1<<16), mark: "causewire.mark." + id.New()}
	if len(subjects) == 0 {
		subjects = []string{"$JS.API.>"}
	}
	for _, subject := range append(slices.Clone(subjects), w.mark) {
		if _, err := w.conn.ChanSubscribe(subject, w.messages); err != nil {
			t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
		}
	}
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the wire reading's subscriptions: %v", err)
	}
	return w
}

// sync reads what the wire carried up to a mark published now on its own connection, on each
// connection it follows, and on the producers of this observation. Each mark carries the name of
// the connection that published it and reaches the channel after every message that connection
// sent before it. Producers supplied for one observation are not followed by later observations.
func (w *causeWire) sync(t *testing.T, producers ...causeWireConn) int {
	t.Helper()
	if err := w.conn.PublishMsg(&natsgo.Msg{Subject: w.mark, Data: []byte(causeWireOwnMark)}); err != nil {
		t.Fatalf("publish the wire mark: %v", err)
	}
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the wire mark: %v", err)
	}
	pending := make([]string, 1, 1+len(w.follows)+len(producers))
	pending[0] = causeWireOwnMark
	for _, scope := range [2][]causeWireConn{w.follows, producers} {
		for _, follow := range scope {
			if err := follow.publish(&natsgo.Msg{Subject: w.mark, Data: []byte(follow.name)}); err != nil {
				t.Fatalf("publish the wire mark on %s: %v", follow.name, err)
			}
			pending = append(pending, follow.name)
		}
	}
	awaited := func() string {
		return "the wire marks of " + strings.Join(pending, " and ") + ", each published after the requests of its connection the count is of"
	}
	what := awaited()
	for len(pending) > 0 {
		msg := testwait.Receive(t, what, w.messages)
		if msg.Subject != w.mark {
			w.log, w.data = append(w.log, msg.Subject), append(w.data, msg.Data)
			continue
		}
		if index := slices.Index(pending, string(msg.Data)); index >= 0 {
			pending = slices.Delete(pending, index, index+1)
			what = awaited()
		}
	}
	return len(w.log)
}

// syncRig fences the stores, listener consumer calls and test consumer reads of the rig being
// measured now. It selects that rig on each call, including after a case replaces its listener.
// Core marks pass a selective relay without releasing or waiting for an intercepted API request.
func (w *causeWire) syncRig(t *testing.T, rig *sessionConsumerRig) int {
	t.Helper()
	ctx := testwait.Context(t)
	return w.sync(t,
		causeWireConn{"the listener's main connection", func(mark *natsgo.Msg) error { return rig.harness.client.Connection().PublishMsg(mark) }},
		causeWireConn{"the listener's session-consumer connection", func(mark *natsgo.Msg) error { return rig.deps.consumers.consumers.Publish(ctx, mark, nil) }},
		causeWireConn{"the test's view of the session consumers", func(mark *natsgo.Msg) error { return rig.consumers.Publish(ctx, mark, nil) }},
	)
}

// syncConsumer fences a secondary listener's completed consumer work while its connection is
// usable. Later heartbeats must not follow a listener the row has stopped or frozen.
func (w *causeWire) syncConsumer(t *testing.T, consumers *bus.SessionConsumers) {
	t.Helper()
	ctx := testwait.Context(t)
	w.sync(t, causeWireConn{"the secondary listener's session-consumer connection", func(mark *natsgo.Msg) error { return consumers.Publish(ctx, mark, nil) }})
}

// count counts subject in the log between from and to.
func (w *causeWire) count(subject string, from, to int) int {
	count := 0
	for _, seen := range w.log[from:to] {
		if seen == subject {
			count++
		}
	}
	return count
}

// awaitPull waits until the log holds a pull request of consumer past from: a relay that restarted
// sends one once its restart has read and settled the consumer (sessionRelays.restart), and the
// pull a relay already runs sends its next only when its request expires, 30 s on.
func (w *causeWire) awaitPull(t *testing.T, consumer string, from int) {
	t.Helper()
	subject := causePullSubject(consumer)
	if slices.Contains(w.log[from:], subject) {
		return
	}
	for {
		msg := testwait.Receive(t, "a pull request of "+consumer+" from the relay's restart", w.messages)
		if msg.Subject == w.mark {
			continue
		}
		w.log, w.data = append(w.log, msg.Subject), append(w.data, msg.Data)
		if msg.Subject == subject {
			return
		}
	}
}

func causeInfoSubject(consumer string) string {
	return "$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer
}

func causePullSubject(consumer string) string {
	return "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + consumer
}
