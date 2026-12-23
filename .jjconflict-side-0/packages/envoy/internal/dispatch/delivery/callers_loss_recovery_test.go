package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeOverLossRig is the delivery intake of a row of
// TestATakeOverReadLostWithItsConnectionEndsTheAttemptAndTheNextAttemptBinds, on a client that
// connects through a hold (testnats.ReplyHold), so the row can lose the reply of one of the
// take-over's reads with its connection, and the lines its intake writes.
type takeOverLossRig struct {
	hold *testnats.ReplyHold
	conn *natsgo.Conn
	d    *heldDurable
	logs func() []map[string]any
}

func newTakeOverLossRig(t *testing.T) *takeOverLossRig {
	t.Helper()
	pool, _ := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), nil, events.NewBroker(), nil, NewAttributor())
	d := &intake.heldDurable
	t.Cleanup(func() {
		stopping, cancel := context.WithTimeout(context.Background(), intakeStopBudget)
		defer cancel()
		d.stop(stopping)
	})
	return &takeOverLossRig{hold: hold, conn: client.Connection(), d: d, logs: logs}
}

// lose holds the replies to the requests whose subject starts with prefix, runs step, waits until
// the hold has withheld its reply, cuts the connection, and waits for step to return, which it must
// while the hold still refuses every reconnect: a step that waited for the reconnect never returns,
// and the row gives up. It then restores the hold and waits for the client to reconnect, for the
// attempt after it.
func (r *takeOverLossRig) lose(t *testing.T, prefix string, step func()) {
	t.Helper()
	held := r.hold.Hold(prefix)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		step()
	}()
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case <-returned:
			t.Fatalf("the step returned before the hold withheld a reply on %s", prefix)
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	testwait.Receive(t, "the step whose reply on "+prefix+" the drop lost to return", returned)
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
}

// loggedError is the error of the first line the intake wrote with msg, and false when it wrote
// none.
func (r *takeOverLossRig) loggedError(msg string) (string, bool) {
	for _, record := range r.logs() {
		if record["msg"] == msg {
			return fmt.Sprint(record["error"]), true
		}
	}
	return "", false
}

// bound requires the intake to deliver from its durable: the attempt after the lost read took it
// over.
func (r *takeOverLossRig) bound(t *testing.T) {
	t.Helper()
	if r.d.subject == "" {
		t.Fatalf("the intake delivers nothing after the attempt made once the connection was back, want it bound; its lines: %v", r.logs())
	}
}

// A take-over's read whose reply the drop of its connection lost ends the attempt it is part of
// while the connection is still down, holding nothing and binding nothing, and the next attempt,
// once the connection is back, takes the durable over: the attempt's read of the durable
// (heldDurable.lookupDurable) goes on to the take-over, whose own read is refused while the
// connection is down and ends it; the take-over's read of the durable (heldDurable.takeOver) and of
// the stream's ends (heldDurable.readStreamEnds) end it at ERROR, naming the loss. Each row's hold
// withholds one reply, then cuts the connection and refuses every reconnect until the attempt has
// returned, so an attempt that waited for the reconnect never returns and the row gives up.
func TestATakeOverReadLostWithItsConnectionEndsTheAttemptAndTheNextAttemptBinds(t *testing.T) {
	t.Parallel()
	durableRead := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.DispatchDeliveryDurable
	lost := bus.ErrRequestLostWithConnection.Error()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *takeOverLossRig)
	}{
		{"heldDurable.lookupDurable, under attempt", func(t *testing.T, r *takeOverLossRig) {
			ctx := testwait.Context(t)
			r.lose(t, durableRead, func() { r.d.attempt(ctx) })
			if r.d.subject != "" {
				t.Fatalf("the attempt whose lookup the drop lost bound the durable at %s", r.d.subject)
			}
			if got, ok := r.loggedError("dispatch delivery: look up NATS consumer"); !ok || !strings.Contains(got, bus.ErrReconnecting.Error()) {
				t.Fatalf("the take-over after the lost lookup logged its read's failure %q (%v), want it ended by its read refused while the connection was down", got, ok)
			}
			r.d.attempt(ctx)
			r.bound(t)
		}},
		{"heldDurable.takeOver's read of the durable", func(t *testing.T, r *takeOverLossRig) {
			ctx := testwait.Context(t)
			if r.d.takeHold(ctx); !r.d.holds() {
				t.Fatal("take the intake's hold, though the test's database is its own")
			}
			r.lose(t, durableRead, func() { r.d.takeOver(ctx) })
			if got, ok := r.loggedError("dispatch delivery: look up NATS consumer"); !ok || !strings.Contains(got, lost) || r.d.subject != "" {
				t.Fatalf("the take-over whose read of the durable the drop lost logged %q (%v) and bound %q, want an ERROR naming %q and nothing bound", got, ok, r.d.subject, lost)
			}
			r.d.takeOver(ctx)
			r.bound(t)
		}},
		{"heldDurable.readStreamEnds", func(t *testing.T, r *takeOverLossRig) {
			ctx := testwait.Context(t)
			if r.d.takeHold(ctx); !r.d.holds() {
				t.Fatal("take the intake's hold, though the test's database is its own")
			}
			r.lose(t, "$JS.API.STREAM.INFO."+bus.Stream, func() { r.d.takeOver(ctx) })
			if got, ok := r.loggedError("dispatch delivery: read the stream's ends to take NATS consumer over"); !ok || !strings.Contains(got, lost) || r.d.subject != "" {
				t.Fatalf("the take-over whose read of the stream's ends the drop lost logged %q (%v) and bound %q, want an ERROR naming %q and nothing bound", got, ok, r.d.subject, lost)
			}
			r.d.takeOver(ctx)
			r.bound(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newTakeOverLossRig(t))
		})
	}
}

// A take-over that keeps the durable (keepDurable) whose update (bus.Client.UpdateExistingConsumer)
// the drop of its connection lost waits for that connection, holding nothing, and sends the same
// update again the moment it is back (retryHeld), so the durable delivers on the kept subject. The
// hold withholds the update's answer, then cuts the connection and lets it back once nats.go reads
// it down. A try lost with its connection runs no retry hook (tuning.retrying); an update whose wait
// the loss did not end waits out its call's bound and backs off, which runs it, and the row fails.
func TestAKeptDurablesUpdateLostWithItsConnectionIsSentAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	r := newTakeOverLossRig(t)
	ctx := testwait.Context(t)
	if r.d.takeHold(ctx); !r.d.holds() {
		t.Fatal("take the intake's hold, though the test's database is its own")
	}
	js := r.d.nats.JS()
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: r.d.name, DeliverSubject: r.conn.NewInbox(), AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable the take-over keeps: %v", err)
	}
	deployed, err := js.ConsumerInfo(bus.Stream, r.d.name)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	kept := deployed.Config
	kept.DeliverSubject = r.conn.NewInbox()
	var backedOff atomic.Int32
	retrying := func(*heldDurable, time.Duration) { backedOff.Add(1) }
	r.d.tuning.retrying.Store(&retrying)

	held := r.hold.Hold("$JS.API.CONSUMER.CREATE." + bus.Stream + "." + r.d.name)
	kepts := make(chan struct{})
	go func() {
		defer close(kepts)
		r.d.keepDurable(kept, deployed, deployed.AckFloor.Stream+1)
	}()
	testwait.Receive(t, "the hold to withhold the update's answer", held.Withheld())
	r.hold.Cut()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (bool, bool) {
		connected := r.conn.IsConnected()
		return connected, !connected
	})
	r.hold.Restore()
	testwait.Receive(t, "the take-over that keeps the durable to end once the connection was back", kepts)
	if n := backedOff.Load(); n != 0 {
		t.Fatalf("the update whose answer the drop lost waited out %d backoffs, want it tried again at the reconnect", n)
	}
	if r.d.subject != kept.DeliverSubject {
		t.Fatalf("the intake delivers on %q after the take-over, want the kept subject %q", r.d.subject, kept.DeliverSubject)
	}
	if info, err := js.ConsumerInfo(bus.Stream, r.d.name); err != nil || info.Config.DeliverSubject != kept.DeliverSubject {
		t.Fatalf("the durable after the take-over = %+v (%v), want it delivering on %q", info, err, kept.DeliverSubject)
	}
}
