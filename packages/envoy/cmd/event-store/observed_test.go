//go:build unix

package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestFetchedSequenceIsCheckpointedBeforeInsert(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "observed")
	msgs := fetchAll(t, js, "payload")
	replica := newFakeCluster(t).replica("first")
	replica.set(false, true)
	w := stepWriter(t, js, url, replica)
	identifyReplicas(t, &w)
	w.stream = checkpointKey("observed")
	if err = w.insertAndAck(context.Background(), msgs); err == nil {
		t.Fatal("expected insert failure")
	}
	if last := replica.own().LastSeen; last != 1 || w.lastSeen != 1 {
		t.Fatalf("own row last_seen=%d, memory=%d; want 1", last, w.lastSeen)
	}
	info, err := js.ConsumerInfo(streamName, "event-store")
	if err != nil || info.NumAckPending != 1 {
		t.Fatalf("batch was acknowledged: %+v %v", info, err)
	}
}
