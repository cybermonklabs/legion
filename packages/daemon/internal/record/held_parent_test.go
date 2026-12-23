package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A hold before retro for the parent's children is not acceptance of the parent's head.
func TestAParentHeldForItsChildrenIsNotAccepted(t *testing.T) {
	t.Parallel()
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
			if open := OpenBeneath(parent, members); !slices.Equal(open, []string{child.Key}) {
				t.Fatalf("OpenBeneath = %v, want [%s] regardless of the parent's acceptance", open, child.Key)
			}
		})
	}
}
