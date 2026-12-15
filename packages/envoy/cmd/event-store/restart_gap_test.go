//go:build unix

package main

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// restoreGapHeld drives one replica to a writer that holds setup's "stream restored" gap and cannot
// insert it: a first writer stores m1..m6 under marks through 3 and through 6, then sees u7 and u8
// with every bus insert refused, so a "no insert lands" mark records seen 8. The stream is restored
// to its snapshot at 3 and n4 published; events.gaps refuses every insert while bus and marks take
// them; a second writer starts, chooses the mark through 3, holds the gap over 4..8 and stores n4.
func restoreGapHeld(t *testing.T) (replica *fakeReplica, url string, stopSecond func()) {
	url = testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "held-gap")
	replica = newFakeCluster(t).replica("first")
	hasMark := func(through, seen uint64) bool {
		for _, m := range replica.marksFinal() {
			if m.Through == through && m.Seen == seen {
				return true
			}
		}
		return false
	}
	publishAll(t, js, "notifications.legion.p.state", "m1", "m2", "m3")
	stop := startWriter(t, url, replica)
	waitUntil(t, "a mark through 3", 15*time.Second, func() bool { return hasMark(3, 3) })
	snapshot := snapshotStream(t, nc)
	publishAll(t, js, "notifications.legion.p.state", "m4", "m5", "m6")
	waitUntil(t, "a mark through 6", 15*time.Second, func() bool { return hasMark(6, 6) })
	replica.refuseInserts(fakeBus)
	publishAll(t, js, "notifications.legion.p.state", "u7", "u8")
	waitUntil(t, "a mark at through 6 recording seen 8", 15*time.Second, func() bool { return hasMark(6, 8) })
	stop()
	if raws := replica.raws(); !maps.Equal(raws, map[string]int{"m1": 1, "m2": 1, "m3": 1, "m4": 1, "m5": 1, "m6": 1}) {
		t.Fatalf("before the restore the replica holds %v; want m1..m6: the case judges nothing", raws)
	}
	restoreStream(t, nc, js, snapshot)
	replica.takeInserts(fakeBus)
	replica.refuseInserts(fakeGaps)
	publishAll(t, js, "notifications.legion.p.state", "n4")
	stopSecond = startWriter(t, url, replica)
	waitUntil(t, "n4 stored", 15*time.Second, func() bool { return replica.raws()["n4"] == 1 })
	// The round that stored n4 reaches its mark step at once: its round mark is blocked by the held
	// gap, and that is where a "no insert lands" mark could land. The wait covers the mark's insert
	// after the bus insert the test just saw.
	time.Sleep(3 * time.Second)
	return replica, url, stopSecond
}

// seenAndReplacedCovered reports whether events.gaps holds a row of the key over 7..8, the
// sequences the first writer saw (u7, u8) and never stored before the restore replaced them.
func seenAndReplacedCovered(replica *fakeReplica) (bool, string) {
	key := streamKey(streamName, "held-gap")
	var all string
	for _, g := range replica.gapsFinal() {
		all += fmt.Sprintf(" [%s %d..%d %q]", g.Stream, g.First, g.Last, g.Reason)
		if g.Stream == key && g.First <= 7 && g.Last >= 8 {
			return true, all
		}
	}
	return false, all
}

// From the security audit of round 12: a writer holding setup's restore gap must not append a mark
// that records a lower seen than the one the gap was found from, or a restart chooses that mark
// and never writes the gap. The second writer stops while the gap is still held; a third, with
// events.gaps taking inserts again, must write it.
func TestARestartWhileARestoreGapIsHeldStillWritesTheGap(t *testing.T) {
	replica, url, stopSecond := restoreGapHeld(t)
	stopSecond()
	replica.takeInserts(fakeGaps)
	stopThird := startWriter(t, url, replica)
	defer stopThird()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _ := seenAndReplacedCovered(replica); ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, all := seenAndReplacedCovered(replica)
	t.Fatalf("after the restart no gap covers 7..8 (u7 and u8 seen and replaced, never stored); gaps:%s; rows %v", all, replica.raws())
}

// The control: the second writer keeps running, and events.gaps takes inserts again. The held gap
// lands.
func TestARestoreGapHeldByARunningWriterLandsOnceGapsAreTakenAgain(t *testing.T) {
	replica, _, stopSecond := restoreGapHeld(t)
	defer stopSecond()
	replica.takeInserts(fakeGaps)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _ := seenAndReplacedCovered(replica); ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, all := seenAndReplacedCovered(replica)
	t.Fatalf("no gap covers 7..8; gaps:%s", all)
}
