package record

import (
	"reflect"
	"testing"
)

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
	t.Run("merged_closes", func(t *testing.T) {
		t.Parallel()
		if wait := CloseWaitOf(mainGate(t, nil)); !wait.Done() {
			t.Errorf("the close with every head merged waits: %+v", wait)
		}
	})
}
