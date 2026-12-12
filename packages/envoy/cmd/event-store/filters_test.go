//go:build unix

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestWriterCreatesOnlyApprovedNotificationFilters(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "filters"}}); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer h.Close()
	t.Setenv("NATS_URLS", url)
	t.Setenv("CLICKHOUSE_URL", h.URL)
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	t.Cleanup(func() { cancel(); <-finished })
	deadline := time.Now().Add(10 * time.Second)
	for {
		info, err := js.ConsumerInfo(streamName, "event-store")
		if err == nil {
			want := []string{"notifications.legion.*.state", "notifications.legion.*.worker", "notifications.legion.wake", "notifications.dispatch.>", "notifications.github.>"}
			if !slices.Equal(info.Config.FilterSubjects, want) {
				t.Fatalf("filters = %v, want %v", info.Config.FilterSubjects, want)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("consumer not created: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
