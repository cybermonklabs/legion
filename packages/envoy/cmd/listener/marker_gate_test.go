package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A fixed-mode listener's main client, on which its durable is created and bound, makes no create
// of its durable at a reconnect until a read of the marker on the new connection says the store is
// still not converted. The window removes listener-<m> (convert replaces it with a fresh name) while
// the listener is cut off, and leaves a sentinel the listener cannot read (the server's STREAM.INFO
// answer stored over it, the deep review's reproduction) or one that says done; the rebuild and bind
// path (startListenerSubscription) then never creates listener-<m> again. The control is today's
// main client, which reads no marker at all and creates it at deliver policy new; the liveness row
// is a sentinel that still says not converted, on which the bind creates it again.
func TestAFixedModeReconnectCreatesNoDurableUntilItReadsTheMarker(t *testing.T) {
	// Not parallel: it requires the reconnect hook's read of the marker within the 4 s its bind
	// loop retries after the restart: the liveness row's bind must land, and the done marker's
	// stop must have come, by then.
	for _, tc := range []struct {
		name      string
		gate      bool
		cutOff    func(t *testing.T, conn *natsgo.Conn)
		created   bool
		converted bool
	}{
		{name: "control: today's client, the sentinel replaced by a STREAM.INFO answer", cutOff: storeStreamInfoOverTheSentinel, created: true},
		{name: "the sentinel replaced by a STREAM.INFO answer", gate: true, cutOff: storeStreamInfoOverTheSentinel},
		{name: "the cutover's done marker", gate: true, cutOff: markTheCutoverDone, converted: true},
		{name: "liveness: a sentinel that still says not converted", gate: true, cutOff: func(*testing.T, *natsgo.Conn) {}, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			ctx := context.Background()
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			client, err := bus.ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			converted := make(chan error, 16)
			if tc.gate {
				client.GateOnMarker(func(err error) { converted <- err })
			}
			if err := client.ReadMarker(ctx); err != nil {
				t.Fatalf("the start's read of a store the cutover has not converted = %v", err)
			}
			durable := listenerwire.ListenerDurable("marker-gate-" + id.New())
			handler := func(msg *natsgo.Msg) { _ = msg.Ack() }
			sub, err := startListenerSubscription(t.Context(), client, durable, handler)
			if err != nil {
				t.Fatalf("the start's bind after the marker read: %v", err)
			}
			if err := sub.Unsubscribe(); err != nil {
				t.Fatal(err)
			}

			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if err := js.DeleteConsumer(bus.Stream, durable); err != nil {
				t.Fatalf("remove %s as the window's convert does: %v", durable, err)
			}
			tc.cutOff(t, admin)
			cut := client.Connection()
			reconnects := cut.Stats().Reconnects
			srv.Stop(t)
			srv.Start(t)
			awaitClientConnected(t, client, cut, reconnects)

			var refusedUnread bool
			for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
				sub, err := startListenerSubscription(t.Context(), client, durable, handler)
				refusedUnread = refusedUnread || errors.Is(err, bus.ErrMarkerUnread)
				if err == nil {
					_ = sub.Unsubscribe()
					break
				}
			}
			check := testnats.Connect(t, uri)
			t.Cleanup(check.Close)
			checkJS, err := check.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			info, infoErr := checkJS.ConsumerInfo(bus.Stream, durable)
			if held := infoErr == nil; held != tc.created {
				t.Fatalf("after the reconnect the server holds %s: %t (%v); want %t", durable, held, infoErr, tc.created)
			}
			if tc.created && info.Config.DeliverPolicy != natsgo.DeliverNewPolicy {
				t.Fatalf("%s was created at %v; want today's deliver policy new", durable, info.Config.DeliverPolicy)
			}
			if tc.gate && !tc.created && !refusedUnread {
				t.Fatal("no bind after the reconnect was refused by the marker gate")
			}
			select {
			case err := <-converted:
				if !tc.converted || !errors.Is(err, bus.ErrConvertedStore) {
					t.Fatalf("the reconnect stopped the listener: %v; want a stop %t", err, tc.converted)
				}
			default:
				if tc.converted {
					t.Fatal("a reconnect over the done marker did not stop the listener")
				}
			}
		})
	}
}

// A registration the marker gate refuses is answered 503 consumer_error, naming the marker and the
// bucket. The control is another failed consumer call, answered with today's text.
func TestARegistrationTheMarkerGateRefusesNamesTheMarker(t *testing.T) {
	t.Parallel()
	delivery := &sessionDelivery{logger: logging.NewWithWriter("test", io.Discard), now: time.Now}
	refusal := delivery.refused("ses_gated", fmt.Errorf("bus: create: %w", bus.ErrMarkerUnread))
	if refusal.status != http.StatusServiceUnavailable || refusal.Reason != deliveryReasonConsumerError ||
		!strings.Contains(refusal.Error, consumernames.SentinelKey) || !strings.Contains(refusal.Error, consumernames.SessionBucket) {
		t.Fatalf("the gate's refusal = %d %s %q; want 503 %s naming %s of %s", refusal.status, refusal.Reason, refusal.Error, deliveryReasonConsumerError, consumernames.SentinelKey, consumernames.SessionBucket)
	}
	control := delivery.refused("ses_gated", errors.New("bus: create: the server did not answer"))
	if control.Reason != deliveryReasonConsumerError || strings.Contains(control.Error, consumernames.SentinelKey) {
		t.Fatalf("control: another failed call = %s %q; want %s naming no marker", control.Reason, control.Error, deliveryReasonConsumerError)
	}
}

// A registration that comes after the session consumers' connection reconnected, while the
// reconnect hook's read of the cutover marker is still out, reads the marker itself on the new
// connection within its own budget, and is answered 200 with its consumer once that read answers
// that the cutover did not convert the store. The relay in front of the connection drops the
// hook's read, which then waits out its own bound, so nothing but the registration's own read can
// open the gate within the row. The control is a sentinel the listener cannot read (the server's
// STREAM.INFO answer stored over it): the registration's own read fails too, and the registration
// is refused 503 consumer_error naming the marker, with nothing written and no consumer created.
func TestARegistrationAfterAReconnectReadsTheMarkerItself(t *testing.T) {
	t.Parallel()
	const markerRead = "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	for _, tc := range []struct {
		name       string
		unreadable bool
	}{
		{name: "a sentinel that says not converted"},
		{name: "control: a sentinel the listener cannot read", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			url := testnats.URL(t)
			admin := testnats.Connect(t, url)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatalf("create the selection bucket: %v", err)
			}
			client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatalf("connect the listener: %v", err)
			}
			t.Cleanup(client.Close)
			relay := startSubjectStallRelay(t, url)
			rig := newSessionConsumerRigWithConnections(t, client, url, relay.relayed, nil, nil)
			holdRouteBounds(rig.deps)
			consumers := rig.deps.consumers.consumers
			consumers.GateOnMarker(func(err error) { t.Errorf("the reconnect stopped the listener: %v", err) })
			if err := consumers.ReadMarker(ctx); err != nil {
				t.Fatalf("the start's read of a store the cutover has not converted = %v", err)
			}
			if tc.unreadable {
				storeStreamInfoOverTheSentinel(t, admin)
			}
			relay.stallFirst(1, markerRead)
			if err := consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session consumers' connection: %v", err)
			}
			testwait.Next(t, "the relay to drop the reconnect hook's read of the marker", &relay.swallowed, func(subject string) bool {
				return subject == markerRead
			})

			const sessionID = "ses_marker_after_reconnect"
			body := consumerRegistration(sessionID, "epoch-1")
			if tc.unreadable {
				refusal := rig.refusedSubscribe(t, body)
				refusal.requireRefused(t, http.StatusServiceUnavailable, deliveryReasonConsumerError)
				if !strings.Contains(refusal.Error, consumernames.SentinelKey) {
					t.Fatalf("the refusal over an unreadable sentinel = %s; want it naming the marker %s", refusal.raw, consumernames.SentinelKey)
				}
				rig.requireNothingWritten(t, sessionID)
				if info, err := rig.consumers.Info(ctx, sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
					t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
				}
				return
			}
			answer := rig.subscribe(t, body)
			if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
				t.Fatalf("the registration after the reconnect = %s; want consumer delivery", answer.raw)
			}
			if _, err := rig.consumers.Info(ctx, sessionID); err != nil {
				t.Fatalf("the consumer of %s after the registration: %v", sessionID, err)
			}
		})
	}
}

// storeStreamInfoOverTheSentinel has the server store its STREAM.INFO answer for the selection
// bucket's stream under the sentinel's key, through a request's reply subject, and waits through
// the shared wait (testwait.Until) until the sentinel reads as malformed, each read made under the
// shared wait's context (testwait.Context) and not the five seconds the store gives a read whose
// context has no deadline, as internal/bus's copy of this helper does.
func storeStreamInfoOverTheSentinel(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.KV_"+consumernames.SessionBucket, "$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, nil); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	store := consumernames.NewKVStore(bus.ConnRequester{Conn: conn})
	testwait.Until(t, "the stored answer to make the sentinel unreadable", func() (string, bool) {
		_, err := store.State(ctx)
		return fmt.Sprintf("the read answered %v", err), errors.Is(err, consumernames.ErrMalformedSentinel) && strings.Contains(err.Error(), "unknown field")
	})
}

// markTheCutoverDone writes the selection bucket's sentinel with the cutover's done marker, as the
// cutover's convert does.
func markTheCutoverDone(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(consumernames.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(consumernames.SentinelKey)
	if err != nil {
		t.Fatal(err)
	}
	store := consumernames.NewKVStore(bus.ConnRequester{Conn: conn})
	state, err := store.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Cutover = consumernames.CutoverDone
	if _, err := store.WriteSentinel(ctx, state, entry.Revision()); err != nil {
		t.Fatal(err)
	}
}

// awaitClientConnected waits until client's connection is up again after a restart and answers
// JetStream: cut is the connection the client held before the server stopped, which had
// reconnected reconnects times by then. A CONNECTED status alone is not that fact: cut still
// reports it until nats.go reads the relay's EOF, and a request sent on it meanwhile is never
// answered, so the bind that sent it (startListenerSubscription's read of its durable) waits out
// its whole bound. So the wait ends once the client's connection is either another one, which the
// client dialled to replace cut once it closed, or cut with its count risen, the count read before
// the status for the reason the bus's connectedAgain gives; that connection is CONNECTED and
// answers a flush; and an account info request on it is answered. It gives up 30 s after the
// restart.
func awaitClientConnected(t *testing.T, client *bus.Client, cut *natsgo.Conn, reconnects uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	for {
		reading := "no connection"
		if conn := client.Connection(); conn != nil {
			count := conn.Stats().Reconnects
			status := conn.Status()
			reading = fmt.Sprintf("status %v, %d reconnect(s) where the connection before the stop had %d", status, count, reconnects)
			// A connection dialled to replace cut counts its reconnects from 0.
			if status == natsgo.CONNECTED && (conn != cut || count > reconnects) {
				if err := conn.Flush(); err != nil {
					reading = fmt.Sprintf("%s, flush: %v", reading, err)
				} else if _, err := client.JS().AccountInfo(natsgo.Context(ctx)); err != nil {
					reading = fmt.Sprintf("%s, account info: %v", reading, err)
				} else {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the client did not connect again within 30 s of the restart: %s", reading)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
