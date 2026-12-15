//go:build unix

package main

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

func restoreStream(t *testing.T, nc *nats.Conn, js nats.JetStreamContext, snapshot testnats.StreamSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := js.DeleteStream(streamName); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, nc, streamName, snapshot); err != nil {
		t.Fatal(err)
	}
}

func snapshotStream(t *testing.T, nc *nats.Conn) testnats.StreamSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snapshot, err := testnats.SnapshotStream(ctx, nc, streamName)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// A stream restore under its id reuses the sequences of messages the writer saw but could not
// store: they are in a gap, the messages published at those sequences after the restore are
// stored, and each message is one row.
func TestStreamRestoreStoresEachMessageOnce(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "restore")
	replica := newFakeCluster(t).replica("first")
	highestMark := func() (through, seen uint64) {
		for _, m := range replica.marksFinal() {
			through, seen = max(through, m.Through), max(seen, m.Seen)
		}
		return through, seen
	}
	publishAll(t, js, "notifications.legion.p.state", "original-1")
	stop := startWriter(t, url, replica)
	waitUntil(t, "a mark through original-1", 15*time.Second, func() bool { through, _ := highestMark(); return through == 1 })
	snapshot := snapshotStream(t, nc)
	replica.refuseInserts(fakeBus)
	publishAll(t, js, "notifications.legion.p.state", "unstored-2", "unstored-3")
	waitUntil(t, "a mark recording the unstored messages as seen", 15*time.Second, func() bool { _, seen := highestMark(); return seen == 3 })
	stop()
	if raws := replica.raws(); !maps.Equal(raws, map[string]int{"original-1": 1}) {
		t.Fatalf("before the restore the replica holds %v; want original-1 alone, or the case judges nothing", raws)
	}
	restoreStream(t, nc, js, snapshot)
	replica.takeInserts(fakeBus)
	publishAll(t, js, "notifications.legion.p.state", "new-2", "new-3", "new-4")
	startWriter(t, url, replica)
	waitUntil(t, "the new messages stored", 15*time.Second, func() bool {
		raws := replica.raws()
		return raws["new-2"] == 1 && raws["new-3"] == 1 && raws["new-4"] == 1
	})
	if got, want := replica.raws(), map[string]int{"original-1": 1, "new-2": 1, "new-3": 1, "new-4": 1}; !maps.Equal(got, want) {
		t.Fatalf("stored rows = %v, want %v", got, want)
	}
	var gaps []fakeGap
	for _, g := range replica.gapsFinal() {
		g.FoundAt = time.Time{}
		gaps = append(gaps, g)
	}
	want := []fakeGap{{Stream: streamKey(streamName, "restore"), First: 2, Last: 3, Reason: reasonRestored + endingCountUnknown}}
	if !slices.Equal(gaps, want) {
		t.Fatalf("gaps = %v, want %v: the seen and replaced range", gaps, want)
	}
}
