//go:build unix

package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestFetchedSequenceIsCheckpointedBeforeInsert(t *testing.T) {
	nc := testnats.Connect(t, testnats.URL(t))
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "observed")
	msgs := fetchAll(t, js, "payload")
	tables := newFakeTables()
	replica, server := serveReplica(t, tables)
	replica.set(false, true)
	w := writer{js: js, stream: checkpointKey("observed"), clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
	if err = w.insertAndAck(context.Background(), msgs); err == nil {
		t.Fatal("expected insert failure")
	}
	if last := tables.checkpoint().LastSeen; last != 1 || w.lastSeen != 1 {
		t.Fatalf("checkpoint last_seen=%d, memory=%d; want 1", last, w.lastSeen)
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 1 {
		t.Fatalf("batch was acknowledged: %+v %v", info, err)
	}
}
