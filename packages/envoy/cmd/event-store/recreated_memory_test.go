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
			b := newRig(t, "first")
			cluster := b.cluster
			replica := cluster.replica("only")
			loop := &driver{writer: b.writer(rigTiming(), captureFilters, replica), r: b}
			firstKey := keysKey("first")
			cluster.keeperDown()
			old := b.publish(names("old", 1, 20)...)
			loop.stepUntil("old-1..20 seen", keysStepLimit, func() bool { return loop.writer.view().seen[firstKey].seq == 20 })
			b.recreate("second")
			fresh := b.publish(names("new", 1, 3)...)
			cluster.keeperUp()
			replica.refuseInserts(fakeGaps)
			loop.stepUntil("new-1..3 marked under the second key", keysStepLimit, func() bool {
				v := loop.writer.view()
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
				loop = &driver{writer: b.writer(rigTiming(), captureFilters, replica), r: b}
			}
			for range keysStepLimit {
				_ = loop.step()
				if len(b.lackingUnder(firstKey, replica, old)) == 0 {
					return
				}
			}
			t.Fatalf("old-1..20, seen under the first key and never stored, are neither stored nor in its gap: lacking %v; first key's gaps %+v", b.lackingUnder(firstKey, replica, old), keysGapsOf(replica, firstKey))
		})
	}
}
