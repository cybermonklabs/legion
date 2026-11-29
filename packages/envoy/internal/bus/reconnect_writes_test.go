package bus_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write while the client's connection is reconnecting fails by name, and is never sent: the
// client keeps no reconnect buffer, so nats.go refuses every send then with its own
// nats.ErrReconnectBufExceeded, "nats: outbound buffer limit exceeded", which names a buffer and
// not the reconnect. A KV write, which takes no deadline, fails at once with an error that says
// NATS is reconnecting and carries nats.go's refusal; a publish waits for the connection within
// its deadline, and one whose deadline ends first fails with that same name. Neither is in the
// bucket or the stream once the server is back.
//
// The KV write waits for nothing, which the row reads by the order of events: the client's clock
// (WithClock) is a fake the row never moves, the clock that every wait of the bus's own for a
// connection rechecks on (reconnectRecheck) and that every deadline the bus arms from
// RequestTimeout runs on, and the server stays down until the last subtest. So a KV write that
// waited for the connection, or for a bound of the bus's, would not return at all, and the wait for
// it (testwait.Returns) would give up, naming it; one that returns has waited for neither. The
// publish's deadline, 500 ms, is its caller's, the bound under test.
//
// No bound of the bus's ends a call the row needs answered. The client's acknowledgement clock
// (WithPublishAcknowledgementClock), on which a stored publish arms its bound (publishBound, 5 s),
// is the same fake, so the deadline publish ends at its caller's 500 ms alone and the control
// publish once the server is back at the shared wait's end (testwait.Context) alone; and the
// bucket's open (EnsureKeyValue) arms its RequestTimeout, its read limits and its hang guard on
// that fake too. The row waits for the open and for the deadline publish through the shared wait
// (testwait.Returns), which names a call that does not return. The bucket's requests and the KV
// write sent once the server is back keep the request wait of the client's JetStream context
// (10 s, nats.go's MaxWait): INFRA-3149 keeps that wait for a client whose requests the row needs
// answered (dispatch://INFRA-3149/comment/49f90db1-3ca9-4911-ae85-2843c52176ca, item 1).
//
// The controls: a send on the client's own connection during the outage fails with nats.go's
// refusal, whose text the two writes' errors must not hold; and once the server is back, the same
// key and the same publish, sent again, are read by the row's observer, so the observer would read
// either write had it reached the server.
//
// Those two writes sent again are also the proof that the failed ones never reached the server, the
// effect of a later action. They are sent once the client has reconnected (it redials 10 ms apart,
// WithReconnectWait, and no verdict reads how long that took) and its reconnect hooks have run for
// that reconnect (HookedConnectionEvents), so the bus's own work on the reconnect is behind them;
// and they are sent on the client's connection, on which nats.go sends a write it held for the
// reconnect ahead of anything sent after it. So a failed write held anywhere and sent on the
// reconnect reached the server before them: the KV write sent again would not be the bucket's first
// revision, and the stream would hold a message on the publish's topic besides the one sent again.
//
// A KV write whose caller holds a deadline waits for the connection within it (bus.Bounded); the
// listener's TestAWriteThroughANATSReconnectWaitsOrFailsByName drives that through its routes.
func TestAWriteThroughANATSReconnectWaitsOrFailsByName(t *testing.T) {
	t.Parallel()
	const (
		reconnecting    = "NATS is reconnecting"
		key             = "written-while-reconnecting"
		publishDeadline = 500 * time.Millisecond
		// reconnectWait is the client's wait between two rounds of nats.go's reconnect attempts
		// (WithReconnectWait). The row waits for the reconnect it needs, and no verdict reads how long
		// that took, the condition INFRA-3149 set on the option.
		reconnectWait = 10 * time.Millisecond
	)
	bufferRefusal := natsgo.ErrReconnectBufExceeded.Error()
	srv, uri := testnats.Start(t)
	held := clocktest.Held()
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithClock(held), bus.WithPublishAcknowledgementClock(held), bus.WithReconnectWait(reconnectWait))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var kv bus.KeyValue
	testwait.Returns(t, "the bucket's open to return, on a client whose clock the row never moves", func() {
		kv, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: "reconnect-writes"})
	})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	item := contracts.Envelope{
		EventID:        "evt-publish-while-reconnecting-by-name",
		Source:         "github",
		SourceEventID:  "source-publish-while-reconnecting-by-name",
		Topic:          "notifications.github.acme.widgets.push.branch.reconnect-writes",
		DedupeKey:      "publish-while-reconnecting-by-name",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a publish whose deadline ends while NATS reconnects",
		TraceID:        "trace-publish-while-reconnecting-by-name",
	}
	// A client that connects in the foreground counts no connection event at its first connection,
	// so this is the count before the reconnect.
	hooked := client.HookedConnectionEvents()

	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })

	t.Run("control: a send on the client's own connection while reconnecting is nats.go's buffer refusal", func(t *testing.T) {
		err := client.Conn.Publish("reconnect-writes.raw", []byte("{}"))
		if !errors.Is(err, natsgo.ErrReconnectBufExceeded) || !strings.Contains(err.Error(), bufferRefusal) {
			t.Fatalf("a send on the client's own connection while reconnecting answered %v, want nats.go's %q", err, bufferRefusal)
		}
	})

	t.Run("a KV write while reconnecting fails at once by name", func(t *testing.T) {
		var err error
		testwait.Returns(t, "the KV write while reconnecting to return, on a client whose clock the row never moves and with the server still down", func() {
			_, err = kv.Put(key, []byte("never sent"))
		})
		if err == nil {
			t.Fatal("a KV write while the server was away reported success")
		}
		if !strings.Contains(err.Error(), reconnecting) || strings.Contains(err.Error(), bufferRefusal) {
			t.Errorf("a KV write while reconnecting failed with %q, want an error naming %q and not %q", err, reconnecting, bufferRefusal)
		}
		if !errors.Is(err, natsgo.ErrReconnectBufExceeded) {
			t.Errorf("a KV write while reconnecting failed with %q, which does not carry nats.go's refusal %q", err, bufferRefusal)
		}
	})

	t.Run("a publish whose deadline ends while reconnecting fails by name", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), publishDeadline)
		defer cancel()
		var err error
		testwait.Returns(t, "the publish whose deadline ends while reconnecting to return, on clocks the row never moves", func() {
			err = client.PublishWithin(ctx, item)
		})
		if err == nil {
			t.Fatal("a publish while the server was away reported success")
		}
		if !strings.Contains(err.Error(), reconnecting) || strings.Contains(err.Error(), bufferRefusal) {
			t.Errorf("a publish whose deadline ended while reconnecting failed with %q, want an error naming %q and not %q", err, reconnecting, bufferRefusal)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a publish whose deadline ended while reconnecting failed with %q, which does not carry its deadline", err)
		}
	})

	t.Run("neither write reaches the server once it is back", func(t *testing.T) {
		srv.Start(t)
		waitFor(t, "the client to reconnect", client.Connected)
		testwait.Until(t, "the client's reconnect hooks to run for the reconnect (the last read is how many connection events they have run for)", func() (uint64, bool) {
			events := client.HookedConnectionEvents()
			return events, events > hooked
		})
		observer := testnats.Connect(t, uri)
		t.Cleanup(observer.Close)
		js, err := observer.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		bucket, err := js.KeyValue("reconnect-writes")
		if err != nil {
			t.Fatalf("open the bucket: %v", err)
		}

		// The control, and the later action that shows the failed writes never reached the server:
		// the same two writes, sent now on the client's connection, are what the observer reads, and
		// nothing reached the bucket or the topic before them.
		revision, err := kv.Put(key, []byte("sent once the server is back"))
		if err != nil {
			t.Fatalf("control: the KV write once the server is back: %v", err)
		}
		// No span of its own: an answer can come late on a loaded machine with nothing wrong.
		if err := client.PublishWithin(testwait.Context(t), item); err != nil {
			t.Fatalf("control: the publish once the server is back: %v", err)
		}
		entry, err := bucket.Get(key)
		if err != nil {
			t.Fatalf("control: the observer did not read the KV write sent once the server was back: %v", err)
		}
		if revision != 1 || entry.Revision() != 1 {
			t.Errorf("the KV write sent once the server was back is the bucket's revision %d (the observer reads %d), want its first: the KV write that failed while reconnecting is in the bucket before it", revision, entry.Revision())
		}
		if _, err := js.GetLastMsg(bus.Stream, item.Topic); err != nil {
			t.Errorf("control: the observer did not read the publish sent once the server was back: %v", err)
		}
		info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: item.Topic})
		if err != nil {
			t.Fatalf("read the stream's messages on %s: %v", item.Topic, err)
		}
		if n := info.State.Subjects[item.Topic]; n != 1 {
			t.Errorf("the stream holds %d message(s) on %s once the publish was sent again, want that one alone: the publish that failed while reconnecting is in the stream", n, item.Topic)
		}
	})
}
