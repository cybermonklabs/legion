package sessionlog

import (
	"encoding/binary"
	"testing"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestUpgradeTranscodesOldCheckpoint(t *testing.T) {
	// Layout 1: empty strings and slices, turn 7, old session Closed, old
	// end code Closed, no lost lease, and the last model had read seq 11.
	var old []byte
	i64 := func(v uint64) { old = binary.LittleEndian.AppendUint64(old, v) }
	i64(12)              // seq
	old = append(old, 0) // parent
	for _, v := range []uint64{7, 0, 0} {
		i64(v)
	} // turn, phase, code
	old = append(old, 0)             // ended-by
	i64(0)                           // step
	old = append(old, 0)             // calling
	i64(0)                           // cancel
	old = append(old, 0, 0, 0, 0, 0) // started, taken, joined, waiting, calls
	i64(6)                           // floor
	old = append(old, 0, 0)          // compacting, method
	for _, v := range []uint64{6, 4, 8} {
		i64(v)
	} // covers-to, old session, old end code
	old = append(old, 0) // lost
	i64(11)              // shown

	encoded, err := transcodeLegacyCore(1, old)
	if err != nil {
		t.Fatal(err)
	}
	got, err := core.Init(core.StateVersion, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if got.Seq != 12 || got.Turn != 7 || got.Phase != core.Idle || got.Floor != 6 || got.Shown != 11 || len(got.Stops) != 0 {
		t.Fatalf("upgrade altered live checkpoint fields or invented stop state: %+v", got)
	}
	if _, err := transcodeLegacyCore(1, append(old, 0)); err == nil {
		t.Fatal("legacy state with trailing bytes was accepted")
	}
	if _, err := transcodeLegacyCore(2, old); err == nil {
		t.Fatal("non-legacy layout was accepted")
	}
}
