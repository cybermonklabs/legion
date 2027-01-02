//go:build testhooks

package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type causeWire struct {
	conn     *natsgo.Conn
	messages chan *natsgo.Msg
	mark     string
	follows  []causeWireConn
	log      []string
	data     [][]byte
}

type causeWireConn struct {
	name    string
	publish func(mark *natsgo.Msg) error
}

const causeWireOwnMark = "the wire's own connection"

func watchCauseWire(t *testing.T, url string, subjects ...string) *causeWire {
	t.Helper()
	// The mark goes out on the listener's own connections, so it is a subject every shared listener's
	// grant may publish, and one that neither the stream nor any listener takes.
	w := &causeWire{conn: testnats.Connect(t, url), messages: make(chan *natsgo.Msg, 1<<16), mark: bus.NotificationTopicPrefix + "causewire.mark." + id.New()}
	if len(subjects) == 0 {
		subjects = []string{"$JS.API.>"}
	}
	for _, subject := range append(slices.Clone(subjects), w.mark) {
		if _, err := w.conn.ChanSubscribe(subject, w.messages); err != nil {
			t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
		}
	}
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wire reading's subscriptions: %v", err)
	}
	return w
}

func (w *causeWire) sync(t *testing.T, producers ...causeWireConn) int {
	t.Helper()
	if err := w.conn.PublishMsg(&natsgo.Msg{Subject: w.mark, Data: []byte(causeWireOwnMark)}); err != nil {
		t.Fatalf("publish the wire mark: %v", err)
	}
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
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

func (w *causeWire) syncRig(t *testing.T, rig *sessionConsumerRig) int {
	t.Helper()
	ctx := testwait.Context(t)
	return w.sync(t,
		causeWireConn{"the listener's main connection", func(mark *natsgo.Msg) error { return rig.harness.client.Connection().PublishMsg(mark) }},
		causeWireConn{"the listener's session-consumer connection", func(mark *natsgo.Msg) error { return rig.deps.consumers.consumers.Publish(ctx, mark, nil) }},
		causeWireConn{"the test's view of the session consumers", func(mark *natsgo.Msg) error { return rig.consumers.Publish(ctx, mark, nil) }},
	)
}

func (w *causeWire) syncConsumer(t *testing.T, consumers *bus.SessionConsumers) {
	t.Helper()
	ctx := testwait.Context(t)
	w.sync(t, causeWireConn{"the secondary listener's session-consumer connection", func(mark *natsgo.Msg) error { return consumers.Publish(ctx, mark, nil) }})
}

func (w *causeWire) count(subject string, from, to int) int {
	count := 0
	for _, seen := range w.log[from:to] {
		if seen == subject {
			count++
		}
	}
	return count
}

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

func (w *causeWire) awaitPullWithin(t *testing.T, consumer string, from int, bound time.Duration) {
	t.Helper()
	subject := causePullSubject(consumer)
	if slices.Contains(w.log[from:], subject) {
		return
	}
	end := time.Now().Add(bound)
	for {
		msg, ok := testwait.Within(w.messages, time.Until(end))
		if !ok {
			t.Fatalf("no pull request of %s came within %s, nor any since wire entry %d: the relay's run of the registration that starts it has not pulled", consumer, bound, from)
		}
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
