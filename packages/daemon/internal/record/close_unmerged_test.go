package record

import (
	"reflect"
	"testing"
)

// LEGION's decision of 2026-12-18 15:49Z (INFRA-3570), on INFRA-6532's mainGate: the issue is never
// closed over a task's passed head that no merged head holds (R16, "no work is lost"); the next change
// carries it. Each case is the close core's Cores/Close/Unmerged.lean (infra-6532/close-unmerged-head):
// mainGateFacts is m's own pull request #12 merged at hm, the read counted and listing no check, and
// t passed at h1, which no merged head holds (main_gate_change).
func TestTheCloseNeverClosesOverAnUnmergedHead(t *testing.T) {
	t.Parallel()
	mainGate := func(t *testing.T, unmerged []UnmergedHead) CloseFacts {
		f := rulesClean(t)
		f.Merge = Merge{Number: 12, Head: "hm", SHA: "m12", Base: "main", Repo: "o/r"}
		f.Unmerged = unmerged
		return f
	}
	t.Run("unmerged_head_holds", func(t *testing.T) {
		t.Parallel()
		wait := CloseWaitOf(mainGate(t, []UnmergedHead{{Task: "t", Head: "h1"}}))
		if wait.Done() {
			t.Errorf("the close over t@h1 waits for nothing, want it held: %+v", wait)
		}
		if want := []UnmergedHead{{Task: "t", Head: "h1"}}; !reflect.DeepEqual(wait.Unmerged, want) {
			t.Errorf("the wait holds %v unmerged, want %v", wait.Unmerged, want)
		}
	})
	t.Run("unread_holds_it_too", func(t *testing.T) {
		t.Parallel()
		f := mainGate(t, []UnmergedHead{{Task: "t", Head: "h1"}})
		f.Read = nil
		if wait := CloseWaitOf(f); wait.Done() || len(wait.Unmerged) != 1 {
			t.Errorf("with no read the wait is done %v and holds %v unmerged, want held on t@h1", wait.Done(), wait.Unmerged)
		}
	})
	// Control: the same facts with t's head merged close, before the rule and after.
	t.Run("merged_closes", func(t *testing.T) {
		t.Parallel()
		if wait := CloseWaitOf(mainGate(t, nil)); !wait.Done() {
			t.Errorf("the close with every head merged waits: %+v", wait)
		}
	})
}
