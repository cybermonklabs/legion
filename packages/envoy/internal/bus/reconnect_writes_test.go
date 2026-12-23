package bus_test

import (
	"context"
	"encoding/json"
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
// The control: a send on the client's own connection during the outage fails with nats.go's
// refusal, whose text the two writes' errors must not hold. Once the server is back, the same key
// and the same publish, sent again, are the bucket's first message and the stream's one message on
// the topic, so neither refused write reached the server ahead of them.
//
// A KV write whose caller holds a deadline waits for the connection within it (bus.BoundedOn); the
// listener's TestAWriteThroughANATSReconnectWaitsOrFailsByName drives that through its routes.
//
//nolint:paralleltest // the KV write's failure has a wall-clock bound of 1 s.
func TestAWriteThroughANATSReconnectWaitsOrFailsByName(t *testing.T) {
	const (
		reconnecting    = "NATS is reconnecting"
		key             = "written-while-reconnecting"
		publishDeadline = 500 * time.Millisecond
	)
	bufferRefusal := natsgo.ErrReconnectBufExceeded.Error()
	srv, uri := testnats.Start(t)
	// The stored publish's own bound (publishBound) runs on the acknowledgement clock, a fake held
	// until the test's give-up, so only a write's own deadline ends it.
	client, err := bus.ConnectOwningStream([]string{uri}, bus.AnsweredUnderAnyTimeout(t, bus.WithPublishAcknowledgementClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: "reconnect-writes"})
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

	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })

	t.Run("control: a send on the client's own connection while reconnecting is nats.go's buffer refusal", func(t *testing.T) {
		err := client.Conn.Publish("reconnect-writes.raw", []byte("{}"))
		if !errors.Is(err, natsgo.ErrReconnectBufExceeded) || !strings.Contains(err.Error(), bufferRefusal) {
			t.Fatalf("a send on the client's own connection while reconnecting answered %v, want nats.go's %q", err, bufferRefusal)
		}
	})

	t.Run("a KV write while reconnecting fails at once by name", func(t *testing.T) {
		began := time.Now()
		_, err := kv.Put(key, []byte("never sent"))
		if err == nil {
			t.Fatal("a KV write while the server was away reported success")
		}
		if !strings.Contains(err.Error(), reconnecting) || strings.Contains(err.Error(), bufferRefusal) {
			t.Errorf("a KV write while reconnecting failed with %q, want an error naming %q and not %q", err, reconnecting, bufferRefusal)
		}
		if !errors.Is(err, natsgo.ErrReconnectBufExceeded) {
			t.Errorf("a KV write while reconnecting failed with %q, which does not carry nats.go's refusal %q", err, bufferRefusal)
		}
		if took := time.Since(began); took > time.Second {
			t.Errorf("a KV write while reconnecting took %s to fail; with no deadline to wait within it fails at once", took)
		}
	})

	t.Run("a publish whose deadline ends while reconnecting fails by name", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), publishDeadline)
		defer cancel()
		err := client.PublishWithin(ctx, item)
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
		// The same two writes, sent now, are the later action: the writes refused while
		// reconnecting returned with their errors, and nats.go sends what it held for the
		// connection ahead of anything sent once it is back, so either one, sent on the reconnect,
		// lands ahead of them. The publish carries an event id of its own, so the stream's
		// duplicate window keeps the two apart.
		revision, err := kv.Put(key, []byte("sent once the server is back"))
		if err != nil {
			t.Fatalf("the KV write once the server is back: %v", err)
		}
		again := item
		again.EventID = item.EventID + "-again"
		// The shared wait's context, not a span of the row's own; the publish's own publishBound
		// (PublishWithin) runs on the acknowledgement clock the row holds until its give-up.
		if err := client.PublishWithin(testwait.Context(t), again); err != nil {
			t.Fatalf("the publish once the server is back: %v", err)
		}
		observer := testnats.Connect(t, uri)
		t.Cleanup(observer.Close)
		js, err := observer.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		if revision != 1 {
			t.Errorf("the KV write once the server is back is the bucket's message %d, want its first: the KV write that failed while reconnecting landed ahead of it", revision)
		}
		bucket, err := js.KeyValue("reconnect-writes")
		if err != nil {
			t.Fatalf("open the bucket: %v", err)
		}
		if entry, err := bucket.Get(key); err != nil || entry.Revision() != revision {
			t.Errorf("the observer read %v, %v of the bucket, want the KV write sent once the server was back, at %d", entry, err, revision)
		}
		info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: item.Topic})
		if err != nil {
			t.Fatalf("read the stream's messages on %s: %v", item.Topic, err)
		}
		if held := info.State.Subjects[item.Topic]; held != 1 {
			t.Errorf("the stream holds %d messages on %s, want the one published once the server was back: the publish that failed while reconnecting is in the stream", held, item.Topic)
		}
		last, err := js.GetLastMsg(bus.Stream, item.Topic)
		if err != nil {
			t.Fatalf("the observer did not read the publish sent once the server was back: %v", err)
		}
		var stored contracts.Envelope
		if err := json.Unmarshal(last.Data, &stored); err != nil || stored.EventID != again.EventID {
			t.Errorf("the stream's last message on %s is %s (%v), want the publish sent once the server was back, %s", item.Topic, last.Data, err, again.EventID)
		}
	})
}
