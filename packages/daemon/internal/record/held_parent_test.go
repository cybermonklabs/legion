package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A parent held before its retro for the issues beneath it (HoldForChildren) waits for them to
// run to done, so the daemon has accepted no head of it: Accepted is false and no ancestor of the
// child reads as accepted. The controls are the issues whose head the daemon has accepted: a
// parent in retro, and one held from retro by a failed claim or a stopped task. Each names the
// child as open beneath it (OpenBeneath).
func TestAParentHeldForItsChildrenIsNotAccepted(t *testing.T) {
	parentKey := "LEGION-208"
	child := Issue{Key: "LEGION-209", Tree: parentKey, Parent: &parentKey, Project: "LEGION", Phase: phase.Admitted, Generation: 1, Status: "todo"}
	for _, tc := range []struct {
		name     string
		phase    phase.Phase
		hold     *Hold
		accepted bool
	}{
		{"held before its retro for its children", phase.Held, &Hold{From: phase.Retro, Reason: HoldForChildren}, false},
		{"in its retro", phase.Retro, nil, true},
		{"held from its retro by a failed claim", phase.Held, &Hold{From: phase.Retro}, true},
		{"held from its retro for a stopped task", phase.Held, &Hold{From: phase.Retro, Reason: HoldTaskStopped}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := Issue{Key: parentKey, Tree: parentKey, Project: "LEGION", Phase: tc.phase, Hold: tc.hold, Generation: 1, Status: "retro"}
			members := []Issue{parent, child}
			if got := Accepted(parent); got != tc.accepted {
				t.Fatalf("Accepted = %v, want %v", got, tc.accepted)
			}
			ancestor, want := AcceptedAncestor(child, byKey(members)), ""
			if tc.accepted {
				want = parentKey
			}
			if ancestor != want {
				t.Fatalf("the accepted ancestor of %s = %q, want %q", child.Key, ancestor, want)
			}
			if open := OpenBeneath(parent, members); !slices.Equal(open, []string{child.Key}) {
				t.Fatalf("OpenBeneath = %v, want %s: the parent's close waits for the child whatever the parent stands in", open, child.Key)
			}
		})
	}
}
