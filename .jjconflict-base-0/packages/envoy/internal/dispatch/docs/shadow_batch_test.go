package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestShadowBatchRebuildsItsPrefixOnce(t *testing.T) {
	t.Parallel()
	base := documentOf(t, "First.\n")
	encoded := crdt.EncodeStateAsUpdateV1(base, nil)
	_, added := peerEdit(t, base, appendBlocks(t, "Second.\n"))
	rebuilds, renders := 0, 0
	shadow := &roomShadow{
		rebuild: func() (*crdt.Doc, error) {
			rebuilds++
			return buildFork(crdt.NewClientID(), encoded)
		},
		renders: func() { renders++ },
	}
	classes := []*queuedClass{
		{documentUpdateClass: documentUpdateClass{seq: 1, update: added, durable: true}},
		{documentUpdateClass: documentUpdateClass{seq: 2, update: added, durable: true, contentChanged: true}},
	}
	got := shadow.measureBatch(prefixRead{ctx: context.Background()}, "room", classes, nil)
	if rebuilds != 1 || len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("rebuilds=%d changed=%v; want one rebuild and [true false]", rebuilds, got)
	}
	if renders != 3 {
		t.Fatalf("the two adjacent classes rendered %d times; want their three distinct states", renders)
	}
	shadow.measureBatch(prefixRead{ctx: context.Background()}, "room", classes, nil)
	if rebuilds != 1 || renders != 3 {
		t.Fatalf("already measured classes rebuilt %d times and rendered %d times", rebuilds, renders)
	}
}

func TestRejectedShadowReleasesItsPrefixAndKeepsObservedClasses(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	state := newRoomState()
	state.released = true
	shadow := &roomShadow{prefix: 17, updates: [][]byte{{1}}, parked: []byte{2}, measured: []shadowRepair{{seq: 1, update: []byte{3}}}}
	service.installShadowLocked(id, state, shadow)
	if !shadow.released || shadow.prefix != 0 || len(shadow.updates) != 0 || len(shadow.parked) != 0 || len(shadow.measured) != 0 {
		t.Fatal("a rejected shadow retained its write's prefix")
	}
	for _, observed := range []bool{false, true} {
		class := &queuedClass{documentUpdateClass: documentUpdateClass{contentChanged: observed}}
		if got := shadow.measure(prefixRead{ctx: t.Context()}, id, class, nil); got != observed {
			t.Fatalf("released shadow changed observed class %t to %t", observed, got)
		}
	}
}

func TestAShadowWithNoRoomOrLoadReleasesItsPrefix(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	closeDocumentRoom(t, service, id)
	if service.srv.GetDoc(id) != nil {
		t.Fatal("the fixture still holds a room")
	}
	if _, loading := service.roomLoads.Load(id); loading {
		t.Fatal("the fixture still holds a room load")
	}
	state := newRoomState()
	shadow := &roomShadow{prefix: 17, updates: [][]byte{{1}}, parked: []byte{2}}
	service.installShadowLocked(id, state, shadow)
	if state.shadow != nil || !shadow.released || shadow.prefix != 0 || len(shadow.updates) != 0 || len(shadow.parked) != 0 {
		t.Fatal("a shadow with no room or load retained its prefix")
	}
}

func TestFoldedShadowPrefixKeepsTheRoomsObservedClass(t *testing.T) {
	t.Parallel()
	shadow := &roomShadow{rebuild: func() (*crdt.Doc, error) { return nil, errors.Join(errors.New("prefix read"), errPrefixFolded) }}
	for _, observed := range []bool{false, true} {
		class := &queuedClass{documentUpdateClass: documentUpdateClass{contentChanged: observed}}
		if got := shadow.measure(prefixRead{ctx: t.Context()}, "room", class, nil); got != observed {
			t.Fatalf("folded prefix changed observed class %t to %t", observed, got)
		}
	}
}

func TestShadowBatchReplaysMeasuredClassesAndRepairsInSequence(t *testing.T) {
	t.Parallel()
	base := documentOf(t, "First.\n")
	encoded := crdt.EncodeStateAsUpdateV1(base, nil)
	peer, second := peerEdit(t, base, appendBlocks(t, "Second.\n"))
	peer, repair := peerEdit(t, peer, appendBlocks(t, "Repair.\n"))
	_, third := peerEdit(t, peer, appendBlocks(t, "Third.\n"))
	rebuilds := 0
	shadow := &roomShadow{rebuild: func() (*crdt.Doc, error) {
		rebuilds++
		return buildFork(crdt.NewClientID(), encoded)
	}}
	first := &queuedClass{documentUpdateClass: documentUpdateClass{seq: 1, update: second, durable: true}}
	if !shadow.measure(prefixRead{ctx: t.Context()}, "room", first, nil) {
		t.Fatal("the first class's added paragraph was classified as unchanged")
	}
	repairs := []shadowRepair{{seq: 2, update: repair}}
	classes := []*queuedClass{
		{documentUpdateClass: documentUpdateClass{seq: 3, update: repair, durable: true, contentChanged: true}},
		{documentUpdateClass: documentUpdateClass{seq: 4, update: third, durable: true}},
	}
	got := shadow.measureBatch(prefixRead{ctx: t.Context()}, "room", classes, repairs)
	if rebuilds != 2 || len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("rebuilds=%d changed=%v; want one rebuild per batch and [false true]", rebuilds, got)
	}
}
