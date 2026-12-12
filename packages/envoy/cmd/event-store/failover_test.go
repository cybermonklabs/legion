//go:build unix

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The next replica holds none of the first one's rows yet, so the writer must read its checkpoint
// from the replica it fails over to and read back what the durable passed.
func TestWriterFailsOverToTheNextReplica(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "failover")
	firstTables, nextTables := newFakeTables(), newFakeTables()
	first, firstServer := serveReplica(t, firstTables)
	next, nextServer := serveReplica(t, nextTables)
	startWriter(t, url, firstServer, nextServer)
	publishAll(t, js, "notifications.legion.p.state", "before-failover")
	waitUntil(t, "before-failover stored on the first replica", 15*time.Second, func() bool { return firstTables.raws()["before-failover"] == 1 && settled(js) })
	first.set(true, false)
	publishAll(t, js, "notifications.legion.p.state", "after-failover")
	waitUntil(t, "after-failover stored on the next replica", 30*time.Second, func() bool { return nextTables.raws()["after-failover"] == 1 })
	if got := nextTables.raws(); got["before-failover"] != 1 || len(got) != 2 {
		t.Fatalf("next replica rows = %v, want both messages once", got)
	}
	if next.checkpointReads() == 0 {
		t.Fatal("the writer did not read its checkpoint from the replica it failed over to")
	}
	if got := firstTables.raws(); got["after-failover"] != 0 {
		t.Fatalf("first replica rows = %v while it was down", got)
	}
}

func TestRecreatedStreamRecordsTheOldStreamsUncoveredRange(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "original")
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	stop := startWriter(t, url, server)
	waitUntil(t, "the first checkpoint", 15*time.Second, func() bool { return tables.checkpoint().Stream != "" && settled(js) })
	replica.set(false, true)
	publishAll(t, js, "notifications.legion.p.state", "unstored-1", "unstored-2", "unstored-3")
	waitUntil(t, "an unstored message seen", 15*time.Second, func() bool { return tables.checkpoint().LastSeen >= 1 })
	stop()
	lastSeen := tables.checkpoint().LastSeen
	if err := js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "replacement")
	replica.set(false, false)
	publishAll(t, js, "notifications.legion.p.state", "replacement-1")
	startWriter(t, url, server)
	waitUntil(t, "replacement-1 stored", 15*time.Second, func() bool { return tables.raws()["replacement-1"] == 1 })
	want := []fakeGap{{Stream: "ENVOY_NOTIFICATIONS@original", First: 1, Last: lastSeen, Reason: reasonRecreated}}
	if got := tables.gapList(); !slices.Equal(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
	if got := tables.checkpoint().Stream; got != "ENVOY_NOTIFICATIONS@replacement" {
		t.Fatalf("checkpoint stream = %q, want the replacement's", got)
	}
}

func TestStreamWithoutPersistentIdentityIsRefused(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer h.Close()
	w := writer{js: js, clickhouse: clickhouse{urls: []string{h.URL}, client: h.Client()}}
	if err := w.setup(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("setup without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
	w.stream = checkpointKey("stable-id")
	if err := w.checkCoverage(context.Background()); !errors.Is(err, bus.ErrNoStreamID) {
		t.Fatalf("coverage without stream identity = %v, want %v", err, bus.ErrNoStreamID)
	}
}
