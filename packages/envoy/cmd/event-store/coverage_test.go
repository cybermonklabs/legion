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
