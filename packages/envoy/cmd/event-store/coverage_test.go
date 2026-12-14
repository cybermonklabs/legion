//go:build unix

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

type injectAfterConsumerInfo struct {
	nats.JetStreamContext
	t *testing.T
}

func (j injectAfterConsumerInfo) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := j.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	if err == nil {
		if _, publishErr := j.Publish("notifications.legion.race", []byte("unseen")); publishErr != nil {
			j.t.Fatal(publishErr)
		}
	}
	return info, err
}

func TestCoverageDoesNotCoverMessagePublishedAfterConsumerRead(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "coverage"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("advanced a checkpoint past an undelivered message")
	}))
	defer h.Close()
	w := writer{js: injectAfterConsumerInfo{JetStreamContext: js, t: t}, stream: checkpointKey("coverage"), clickhouse: clickhouse{urls: []string{h.URL}, client: h.Client()}}
	if err = w.checkCoverage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.covered != 0 {
		t.Fatalf("covered through %d; message 1 is still pending", w.covered)
	}
	// JetStream acknowledges the publish before its consumer's pending count is updated.
	waitUntil(t, "the published message to become pending", 30*time.Second, func() bool {
		info, err := js.ConsumerInfo(streamName, "event-store")
		if err != nil {
			t.Fatal(err)
		}
		return info.NumPending == 1
	})
}

// staleCount answers the durable's info as nats-server does before the durable has counted the
// newest message the stream acknowledged: the pending count is one message short.
type staleCount struct {
	nats.JetStreamContext
}

func (j staleCount) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := j.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	if err == nil && info.NumPending > 0 {
		short := *info
		short.NumPending--
		return &short, nil
	}
	return info, err
}

func TestCoverageDoesNotTrustAPendingCountBehindTheStream(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "stale-count")
	if _, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters}); err != nil {
		t.Fatal(err)
	}
	publishAll(t, js, "notifications.legion.p.state", "uncounted-1")
	waitUntil(t, "the real count to hold uncounted-1", 30*time.Second, func() bool {
		info, err := js.ConsumerInfo(streamName, "event-store")
		return err == nil && info.NumPending == 1
	})
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	w := stepWriter(t, staleCount{js}, url, server)
	w.stream = checkpointKey("stale-count")
	ctx := context.Background()
	if err = w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if w.covered != 0 || tables.checkpoint().Covered != 0 {
		t.Fatalf("covered through %d, stored %d, while the stream holds uncounted-1 at sequence 1 undelivered", w.covered, tables.checkpoint().Covered)
	}
	// Control: once the durable delivered the message and the writer stored it, the check covers it.
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, nats.MaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err = w.insertAndAck(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	if err = w.checkCoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if w.covered != 1 {
		t.Fatalf("covered through %d after uncounted-1 was stored and acknowledged, want 1", w.covered)
	}
}

func TestCoveredExcludedMessagesExpireWithoutGap(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, MaxAge: time.Second, Metadata: map[string]string{bus.StreamIDMetadataKey: "coverage"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy, FilterSubjects: captureFilters})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.agent.test", []byte("excluded")); err != nil {
		t.Fatal(err)
	}
	tables := newFakeTables()
	_, server := serveReplica(t, tables)
	w := writer{js: js, stored: storedReader(t, testnats.URL(t)), stream: checkpointKey("coverage"), clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
	if err = w.checkCoverage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.covered != 1 {
		t.Fatalf("checkpoint = %d, want 1", w.covered)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := js.StreamInfo(streamName)
		if err != nil {
			t.Fatal(err)
		}
		if info.State.Msgs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("excluded message did not expire")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err = w.checkCoverage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v for covered messages", gaps)
	}
}
