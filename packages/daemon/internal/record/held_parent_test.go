package record

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A parent in its retro, or held from its retro by a failed claim or a stopped task, is one whose
// head the daemon has accepted (Accepted), and OpenBeneath names the child beneath it whatever the
// parent's acceptance.
func TestAParentInOrHeldFromItsRetroIsAccepted(t *testing.T) {
	parentKey := "LEGION-208"
	child := Issue{Key: "LEGION-209", Tree: parentKey, Parent: &parentKey, Project: "LEGION", Phase: phase.Admitted, Generation: 1, Status: "todo"}
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		hold  *Hold
	}{
		{"in its retro", phase.Retro, nil},
		{"held from its retro by a failed claim", phase.Held, &Hold{From: phase.Retro}},
		{"held from its retro for a stopped task", phase.Held, &Hold{From: phase.Retro, Reason: HoldTaskStopped}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := Issue{Key: parentKey, Tree: parentKey, Project: "LEGION", Phase: tc.phase, Hold: tc.hold, Generation: 1, Status: "retro"}
			members := []Issue{parent, child}
			if !Accepted(parent) {
				t.Fatal("Accepted = false, want true")
			}
			if open := OpenBeneath(parent, members); !slices.Equal(open, []string{child.Key}) {
				t.Fatalf("OpenBeneath = %v, want [%s] regardless of the parent's acceptance", open, child.Key)
			}
		})
	}
}
