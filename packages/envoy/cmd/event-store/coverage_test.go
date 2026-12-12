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
	si, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	w := writer{js: injectAfterConsumerInfo{JetStreamContext: js, t: t}, incarnation: streamIncarnation(si), clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	if err = w.checkCoverage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.covered != 0 {
		t.Fatalf("covered through %d; message 1 is still pending", w.covered)
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumPending != 1 {
		t.Fatalf("control: pending=%+v error=%v", info, err)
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
	_, err = js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: "event-store", AckPolicy: nats.AckExplicitPolicy, FilterSubjects: []string{"notifications.legion.*.state", "notifications.legion.*.worker", "notifications.legion.wake", "notifications.dispatch.>", "notifications.github.>"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.agent.test", []byte("excluded")); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == "INSERT INTO events.gaps FORMAT JSONEachRow" {
			t.Error("wrote a gap for covered messages")
		}
	}))
	defer h.Close()
	si, err := js.StreamInfo(streamName)
	if err != nil {
		t.Fatal(err)
	}
	w := writer{js: js, incarnation: streamIncarnation(si), clickhouse: clickhouse{url: h.URL, client: h.Client()}}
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
}
