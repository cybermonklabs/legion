//go:build unix

package main

import "testing"

// From the security audit of round 12: a key the writer knows only in memory. Keeper is down
// from the first start, so the first key never reaches a mark while the writer sees old-1..20.
// The stream is recreated under a new id, Keeper comes back, and events.gaps refuses every insert,
// so the first key's "stream recreated" gap is held while the new key's marks land. A restart
// before events.gaps takes inserts again must still write that gap; the control keeps the same
// process running.
func TestAnOldKeyKnownOnlyInMemoryKeepsItsGapAcrossARestart(t *testing.T) {
	for _, c := range []struct {
		name    string
		restart bool
	}{
		{name: "restart", restart: true},
		{name: "running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newKeysBus(t, "first")
			cluster := newFakeCluster(t)
			replica := cluster.replica("only")
			loop := &keysLoop{t: t, w: b.writer(keysTiming(), replica)}
			firstKey := keysKey("first")
			cluster.keeperDown()
			old := b.publish("old", 1, 20)
			loop.until("old-1..20 seen", func() bool { return loop.w.view().seen[firstKey].seq == 20 })
			b.recreate("second")
			fresh := b.publish("new", 1, 3)
			cluster.keeperUp()
			replica.refuseInserts(fakeGaps)
			loop.until("new-1..3 marked under the second key", func() bool {
				v := loop.w.view()
				return v.key == keysKey("second") && v.p == 3
			})
			if g := keysGapsOf(replica, firstKey); len(g) != 0 {
				t.Fatalf("the first key's gap landed while events.gaps refused inserts: %+v; the case judges nothing", g)
			}
			if unheld := unheldOn(replica, fresh); len(unheld) > 0 {
				t.Fatalf("the second key's messages are not stored: %v; the case judges nothing", unheld)
			}
			replica.takeInserts(fakeGaps)
			if c.restart {
				loop = &keysLoop{t: t, w: b.writer(keysTiming(), replica)}
			}
			for range keysStepLimit {
				_ = loop.step()
				if len(lackingOn(b.js, replica, firstKey, old)) == 0 {
					return
				}
			}
			t.Fatalf("old-1..20, seen under the first key and never stored, are neither stored nor in its gap: lacking %v; first key's gaps %+v", lackingOn(b.js, replica, firstKey, old), keysGapsOf(replica, firstKey))
		})
	}
}
