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

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAFixedSessionMarkerNeverGatesTheListenersDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		marker    func(*testing.T, *natsgo.Conn)
		converted bool
		held      bool
	}{
		{name: "unread marker, a missing durable", marker: storeStreamInfoOverTheSentinel},
		{name: "unread marker, a durable to correct", marker: storeStreamInfoOverTheSentinel, held: true},
		{name: "converted marker, a missing durable", marker: markTheCutoverDone, converted: true},
		{name: "converted marker, a durable to correct", marker: markTheCutoverDone, converted: true, held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			srv, uri := testnats.Start(t)
			admin := testnats.Connect(t, uri)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			rig := newSessionConsumerRigOn(t, client, uri)
			converted := make(chan error, 16)
			if err := startConsumerNaming(config.Service{}, rig.deps.consumers.consumers, nil, rig.deps.client, metrics.New(), logging.NewWithWriter("test", io.Discard), func(err error) { converted <- err }); err != nil {
				t.Fatalf("the start over a store the cutover has not converted = %v", err)
			}
			durable := bus.ListenerDurable("marker-gate-" + id.New())
			var created time.Time
			if row.held {
				earlier := listenerDurableConfig(client, durable)
				earlier.DeliverPolicy, earlier.MaxAckPending = natsgo.DeliverNewPolicy, earlier.MaxAckPending-1
				info, err := client.JS().AddConsumer(bus.Stream, &earlier, natsgo.Context(ctx))
				if err != nil {
					t.Fatal(err)
				}
				created = info.Created
			}
			row.marker(t, admin)
			cut := client.Connection()
			reconnects := cut.Stats().Reconnects
			srv.Stop(t)
			srv.Start(t)
			awaitClientConnected(t, client, cut, reconnects)
			sub, err := startListenerSubscription(ctx, client, durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil)
			if err != nil {
				t.Fatalf("bind the durable while the sessions' marker refuses: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			awaitPushBound(t, client, durable, true, "the fixed durable to be bound")
			info, err := client.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			if want := listenerDurableConfig(client, durable).MaxAckPending; info.Config.MaxAckPending != want {
				t.Fatalf("the bound durable allows %d unacknowledged messages, want %d", info.Config.MaxAckPending, want)
			}
			if row.held && !info.Created.Equal(created) {
				t.Fatalf("the durable of %v was replaced by one of %v", created, info.Created)
			}
			refusal := rig.refusedSubscribe(t, consumerRegistration("ses_marker_refused", "epoch-1"))
			refusal.requireRefused(t, http.StatusServiceUnavailable, string(refusedConsumerError))
			rig.requireNothingWritten(t, "ses_marker_refused")
			if !strings.Contains(refusal.Error, consumernames.SentinelKey) {
				t.Fatalf("registration refusal %s does not name the marker", refusal.raw)
			}
			if row.converted {
				if err := testwait.Receive(t, "the sessions' connection to report the converted store", converted); !errors.Is(err, bus.ErrConvertedStore) {
					t.Fatalf("the reconnect reported %v, want the converted store", err)
				}
			}
		})
	}
}

func TestAListenerReadsNoSessionsPlaceBeforeItsConnectionReadsTheMarker(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_place"
	ctx := testwait.Context(t)
	srv, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	if _, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	link := testnats.StartProxy(t, uri)
	rig := newSessionConsumerRigWithConnections(t, client, uri, link.URL(), nil, nil)
	converted := make(chan error, 16)
	if err := startConsumerNaming(config.Service{}, rig.deps.consumers.consumers, nil, rig.deps.client, metrics.New(), logging.NewWithWriter("test", io.Discard), func(err error) { converted <- err }); err != nil {
		t.Fatalf("the start over a store the cutover has not converted = %v", err)
	}
	durable := bus.ListenerDurable("marker-gate-" + id.New())
	received := make(chan string, 4)
	sub, err := startListenerSubscription(ctx, client, durable, func(msg *natsgo.Msg) {
		_ = msg.Ack()
		received <- string(msg.Data)
	}, nil)
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if floor, known, err := client.SessionReadFloor(ctx, sessionID); err != nil || known {
		t.Fatalf("the place of a session with no consumer = %d, %t, %v, want none before the cut", floor, known, err)
	}

	markTheCutoverDone(t, admin)
	link.Cut()
	cut := client.Connection()
	reconnects := cut.Stats().Reconnects
	srv.Stop(t)
	srv.Start(t)
	awaitClientConnected(t, client, cut, reconnects)
	if _, err := client.JS().Publish("notifications.team.place", []byte("while the sessions' connection is down"), natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the durable's message while the sessions' connection is down", received); got != "while the sessions' connection is down" {
		t.Fatalf("the durable received %q", got)
	}
	requireNoPlace := func(when string) error {
		t.Helper()
		read, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		floor, known, err := client.SessionReadFloor(read, sessionID)
		if err == nil {
			t.Fatalf("the place of a session of a converted store %s = %d, %t, want a refusal", when, floor, known)
		}
		return err
	}
	_ = requireNoPlace("while the sessions' connection is down")
	link.Restore()
	if err := testwait.Receive(t, "the sessions' connection to report the converted store", converted); !errors.Is(err, bus.ErrConvertedStore) {
		t.Fatalf("the reconnect reported %v, want the converted store", err)
	}
	if err := requireNoPlace("once the sessions' connection is back"); !errors.Is(err, bus.ErrMarkerUnread) {
		t.Fatalf("the place of a session once the sessions' connection is back is refused with %v, want %v", err, bus.ErrMarkerUnread)
	}
}

func TestARegistrationTheMarkerGateRefusesNamesTheMarker(t *testing.T) {
	t.Parallel()
	delivery := &sessionDelivery{logger: logging.NewWithWriter("test", io.Discard), now: time.Now}
	refusal := delivery.refused("ses_gated", fmt.Errorf("bus: create: %w", bus.ErrMarkerUnread))
	if refusal.status != http.StatusServiceUnavailable || refusal.Reason != refusedConsumerError ||
		!strings.Contains(refusal.Error, consumernames.SentinelKey) || !strings.Contains(refusal.Error, consumernames.SessionBucket) {
		t.Fatalf("the gate's refusal = %d %s %q; want 503 %s naming %s of %s", refusal.status, refusal.Reason, refusal.Error, refusedConsumerError, consumernames.SentinelKey, consumernames.SessionBucket)
	}
	control := delivery.refused("ses_gated", errors.New("bus: create: the server did not answer"))
	if control.Reason != refusedConsumerError || strings.Contains(control.Error, consumernames.SentinelKey) {
		t.Fatalf("control: another failed call = %s %q; want %s naming no marker", control.Reason, control.Error, refusedConsumerError)
	}
}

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
				refusal.requireRefused(t, http.StatusServiceUnavailable, string(refusedConsumerError))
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
