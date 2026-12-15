//go:build unix

package main

import (
	"context"
	"fmt"
	"slices"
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

// rigMsg is one message a case published: its payload, unique within the case, and its sequence.
type rigMsg struct {
	raw string
	seq uint64
}

// rigSample is the first few of names, and how many more there are.
func rigSample(names []string) string {
	if len(names) <= 8 {
		return strings.Join(names, " ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:8], " "), len(names)-8)
}

// unheldOn is the payload of each of msgs that rep's events.bus FINAL lacks, whatever gap covers
// it: rule 7's assertion.
func unheldOn(rep *fakeReplica, msgs []rigMsg) []string {
	held := rep.raws()
	var unheld []string
	for _, m := range msgs {
		if held[m.raw] == 0 {
			unheld = append(unheld, m.raw)
		}
	}
	return unheld
}

// lackingOn is the no-loss assertion: the payload of each of msgs, published under key, that rep
// holds neither in events.bus FINAL nor, once the stream js reads no longer holds it under key,
// inside a gap row of key. A gap excuses no message the stream still holds; a key the stream no
// longer carries holds none.
func lackingOn(js nats.JetStreamContext, rep *fakeReplica, key string, msgs []rigMsg) []string {
	held, gaps := rep.raws(), rep.gapsFinal()
	info, err := js.StreamInfo(streamName)
	current := err == nil && streamKey(streamName, info.Config.Metadata[bus.StreamIDMetadataKey]) == key
	var lacking []string
	for _, m := range msgs {
		if held[m.raw] > 0 {
			continue
		}
		inStream := false
		if current {
			stored, err := js.GetMsg(streamName, m.seq)
			inStream = err == nil && string(stored.Data) == m.raw
		}
		if !inStream && slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.Stream == key && g.First <= m.seq && m.seq <= g.Last }) {
			continue
		}
		lacking = append(lacking, m.raw)
	}
	return lacking
}
