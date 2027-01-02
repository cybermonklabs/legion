//go:build testhooks

package docs

import (
	"maps"
	"runtime"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// TestTheFirstCommitIntoALoadedRoomEncodesNoWholeState proves that the first commit into a
// resident room after it loads encodes none of the room's whole state: it allocates less than half
// the room's encoded state more than the room's second commit does, where an encoding of the whole
// state allocates at least the state's size.
//
//nolint:paralleltest // it counts the bytes the process allocated around each commit (runtime.ReadMemStats), which a test beside it would add to.
func TestTheFirstCommitIntoALoadedRoomEncodesNoWholeState(t *testing.T) {
	service, id := newResidentReadService(t, residentLead+proseFixture100KiB(t))
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	state := int64(len(crdt.EncodeStateAsUpdateV1(peer.room(), nil)))
	target := peer.text(residentTarget)
	commit := func(insert string) int64 {
		t.Helper()
		peer.edit(func(txn *crdt.Transaction) { target.Insert(txn, 0, insert, nil) })
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		peer.flush()
		runtime.ReadMemStats(&after)
		if !maps.Equal(peer.room().StateVector(), peer.doc.StateVector()) {
			t.Fatalf("the room does not hold the commit that inserted %q", insert)
		}
		waitForLandedAppends(t, service, id)
		return int64(after.TotalAlloc - before.TotalAlloc)
	}
	first := commit("First ")
	second := commit("Second ")
	t.Logf("the room's state encodes to %d bytes; its first commit allocated %d bytes, its second %d", state, first, second)
	if first-second >= state/2 {
		t.Errorf("the first commit after the room loaded allocated %d bytes more than the second, at least half the room's %d-byte encoded state: it encoded the whole state", first-second, state)
	}
}
