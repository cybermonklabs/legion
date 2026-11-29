package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Either a head move or a base push can make an open pull request conflict. Every active issue
// asks for a read on either move. The review round's own reason to read is not this gate's.
func TestTheMergeStateReadGateAsksForEachReasonAlone(t *testing.T) {
	in := func(at phase.Phase) record.Issue { return record.Issue{Key: "LEGION-208", Phase: at} }
	heldFrom := func(at phase.Phase) record.Issue {
		return record.Issue{Key: "LEGION-208", Phase: phase.Held, Hold: &record.Hold{From: at}}
	}
	for _, tc := range []struct {
		name  string
		issue record.Issue
		fact  MergeStateFact
		want  bool
	}{
		{"a review in reviewing", in(phase.Reviewing), MergeStateFactOther, false},
		{"a settlement in merging", in(phase.Merging), MergeStateFactOther, false},
		{"a head move in planning", in(phase.Planning), MergeStateFactHeadMove, true},
		{"a head move in implementing", in(phase.Implementing), MergeStateFactHeadMove, true},
		{"a head move in testing", in(phase.Testing), MergeStateFactHeadMove, true},
		{"a head move in reviewing", in(phase.Reviewing), MergeStateFactHeadMove, true},
		{"a head move in accepting", in(phase.Accepting), MergeStateFactHeadMove, true},
		{"a head move in retro", in(phase.Retro), MergeStateFactHeadMove, true},
		{"a head move in merging", in(phase.Merging), MergeStateFactHeadMove, true},
		{"a head move of an issue held from implementing", heldFrom(phase.Implementing), MergeStateFactHeadMove, true},
		{"a head move of an issue that left the workflow", in(phase.Done), MergeStateFactHeadMove, false},
		{"a head move in admitted", in(phase.Admitted), MergeStateFactHeadMove, true},
		{"a base push in planning", in(phase.Planning), MergeStateFactBasePush, true},
		{"a base push in implementing", in(phase.Implementing), MergeStateFactBasePush, true},
		{"a base push of an issue held from implementing", heldFrom(phase.Implementing), MergeStateFactBasePush, true},
		{"a base push in testing", in(phase.Testing), MergeStateFactBasePush, true},
		{"a base push in reviewing", in(phase.Reviewing), MergeStateFactBasePush, true},
		{"a base push in accepting", in(phase.Accepting), MergeStateFactBasePush, true},
		{"a base push in retro", in(phase.Retro), MergeStateFactBasePush, true},
		{"a base push in merging", in(phase.Merging), MergeStateFactBasePush, true},
		{"a base push of an issue held from accepting", heldFrom(phase.Accepting), MergeStateFactBasePush, true},
		{"a base push of an issue outside the workflow", record.Issue{Phase: phase.Implementing, Status: "backlog"}, MergeStateFactBasePush, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MergeStateReadOwed(tc.issue, tc.fact); got != tc.want {
				t.Fatalf("MergeStateReadOwed = %v, want %v", got, tc.want)
			}
		})
	}
}
