package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A hold before retro for the parent's children is not acceptance of the parent's head. The
// controls are the issues whose head the daemon has accepted: a parent in retro, one held from
// retro by a failed claim and one held from retro for an escalation. The escalation is the control
// with a hold reason other than children: an Accepted that read every hold with a reason as
// unaccepted passes the other rows.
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
		{"held from its retro for an escalation", phase.Held, &Hold{From: phase.Retro, Reason: HoldEscalated}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := Issue{Key: parentKey, Tree: parentKey, Project: "LEGION", Phase: tc.phase, Hold: tc.hold, Generation: 1, Status: "retro"}
			members := []Issue{parent, child}
			if got := Accepted(parent); got != tc.accepted {
				t.Fatalf("Accepted = %v, want %v", got, tc.accepted)
			}
			if open := OpenBeneath(parent, members); !slices.Equal(open, []string{child.Key}) {
				t.Fatalf("OpenBeneath = %v, want [%s] regardless of the parent's acceptance", open, child.Key)
			}
		})
	}
}
