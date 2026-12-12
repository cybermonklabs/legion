//go:build unix

package main

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestStreamIncarnationChangesAfterRecreation(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "original"}}
	original, err := js.AddStream(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.Publish("notifications.legion.test", []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	if err = js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	cfg.Metadata[bus.StreamIDMetadataKey] = "replacement"
	replacement, err := js.AddStream(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if streamIncarnation(original) == streamIncarnation(replacement) {
		t.Fatalf("recreated streams share incarnation %q", streamIncarnation(original))
	}
	if _, err = js.Publish("notifications.legion.test", []byte("new")); err != nil {
		t.Fatal(err)
	}
}
