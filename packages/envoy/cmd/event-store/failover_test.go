//go:build unix

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Setup reads the replicas before it reads the stream, so the refusal shows only where a replica
// answers.
func TestStreamWithoutPersistentIdentityIsRefused(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	w := stepWriter(t, js, url, defaultTiming(), newFakeCluster(t).replica("only"))
	if err := w.setup(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("setup without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
}
