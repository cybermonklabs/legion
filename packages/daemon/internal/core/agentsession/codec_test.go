package agentsession

import (
	"reflect"
	"strings"
	"testing"
)

// A checkpoint names the layout of its core_state, and Init reads that layout: a state this release
// wrote reads back whole, and a state in a layout a later release wrote is refused by its layout,
// even when its bytes would decode as this release's state.
func TestInitReadsTheCheckpointsLayout(t *testing.T) {
	s := State{
		Seq: 41, Parent: "parent", Turn: 3, Phase: Running, Step: 2, Calling: true, Cancel: Cancelling,
		Started: []int64{7}, Taken: []int64{8}, Joined: []int64{9}, Waiting: []int64{10, 11},
		Calls: []Call{{ID: "c1", Placement: PlaceDriver, Turn: 3, Status: Started, Opened: 12, EndsTurn: true}},
		Floor: 5, Compacting: true, Method: "soft", CoversTo: 6, Session: SessionClosing, EndCode: CodeCancelled, Shown: 6,
	}
	encoded := EncodeState(s)
	got, err := Init(StateVersion, encoded)
	if err != nil || !reflect.DeepEqual(got, s) {
		t.Fatalf("Init(%d, EncodeState(s)) = %+v, %v; want %+v", StateVersion, got, err, s)
	}
	if got, err := Init(StateVersion, nil); err != nil || !reflect.DeepEqual(got, State{}) {
		t.Fatalf("an empty core_state is %+v, %v; want a new session", got, err)
	}
	if _, err := Init(StateVersion+1, encoded); err == nil || !strings.Contains(err.Error(), "newer than this release reads") {
		t.Fatalf("a later layout holding bytes this release can decode: %v; want it refused as a later layout", err)
	}
	if _, err := Init(-1, encoded); err == nil {
		t.Fatal("layout -1 was read; want it refused")
	}
	if _, err := Init(StateVersion, append(encoded, 0)); err == nil || !strings.Contains(err.Error(), "1 bytes remain after the fields of layout") {
		t.Fatalf("a byte after the layout's fields: %v; want it refused", err)
	}
	// Layout 2 has four zero rewind fields here, after layout 1's eight-byte Shown.
	layout1 := encoded[:len(encoded)-4]
	if got, err := Init(1, layout1); err != nil || !reflect.DeepEqual(got, s) {
		t.Fatalf("Init(1, a layout-1 state) = %+v, %v; want %+v", got, err, s)
	}
	if _, err := Init(1, encoded); err == nil {
		t.Fatal("layout 1 accepted the layout-2 rewind fields")
	}
	if _, err := Init(StateVersion, layout1); err == nil {
		t.Fatal("layout 2 accepted a layout-1 state missing the rewind fields")
	}
	layout0 := layout1[:len(layout1)-8]
	old := s
	old.Shown = 0
	if got, err := Init(0, layout0); err != nil || !reflect.DeepEqual(got, old) {
		t.Fatalf("Init(0, a layout-0 state) = %+v, %v; want %+v, Shown 0", got, err, old)
	}
	if _, err := Init(1, layout0); err == nil {
		t.Fatal("a layout-0 state read as layout 1; want it refused for its missing Shown")
	}
}
