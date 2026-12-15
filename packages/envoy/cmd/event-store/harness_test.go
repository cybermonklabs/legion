//go:build unix

package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// notificationStream creates the notification stream with persistent id id. In memory: a file
// stream deleted and created again at once under its name sometimes fails to create its store
// ("error creating store for stream"), as two recreation tests did in 2 of 180 runs under -race.
func notificationStream(t *testing.T, js nats.JetStreamContext, id string) {
	t.Helper()
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
		t.Fatal(err)
	}
}

func publishAll(t *testing.T, js nats.JetStreamContext, subject string, payloads ...string) {
	t.Helper()
	for _, payload := range payloads {
		if _, err := js.Publish(subject, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
}

// storedReader reads the stream's stored messages as the writer does, through a bus client of its
// own that the test closes when it ends.
func storedReader(t *testing.T, url string) func(context.Context, string, uint64) (bus.StoredMessage, error) {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName("event-store-test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client.NextStoredMessage
}

func waitUntil(t *testing.T, what string, within time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The helpers below drive the writer itself over the fakes.

// startWriter runs the writer's command against natsURL and the replicas, in that order, and
// returns a stop that waits for it to end.
func startWriter(t *testing.T, natsURL string, replicas ...*fakeReplica) (stop func()) {
	t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		if urls[i] = replica.URL(); urls[i] == "" {
			t.Fatalf("replica %s has no address to list", replica.name)
		}
	}
	t.Setenv("NATS_URLS", natsURL)
	t.Setenv("CLICKHOUSE_URLS", strings.Join(urls, ","))
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-finished; err != nil {
				t.Errorf("writer: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}
