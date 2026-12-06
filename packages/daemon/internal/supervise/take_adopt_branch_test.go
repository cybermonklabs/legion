package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A take of a phase task adopts the working copy of the branch its start named (Delivery.Branch),
// as today's send does (TestTheAdoptionIsOfTheDeliverysBranch): the take adopts the branch of the
// pending delivery it captured under the machine's lock (takePending, adoptTake), and a task of no
// branch adopts the issue's own working copy. The adoption is the take's, made once the worker
// takes the task, and not the queueing's.
func TestATakesAdoptionIsOfTheDeliverysBranch(t *testing.T) {
	for _, tc := range []struct {
		name, branch string
	}{
		{"a task of a branch of its own", "legion/LEGION-208.b"},
		{"a task of no branch", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyForHold(t, queuedClaim(), adoptsWorkingCopy)
			h.deliver(RequestDeliver{Task: "implement task b", Phase: phase.Implementing, Branch: tc.branch})
			if p := h.pending(); p.Number == 0 || p.Branch != tc.branch {
				t.Fatalf("the queued task is %+v, want a numbered task of the branch %q", p, tc.branch)
			}
			h.wantCalls("AdoptWorkingCopy", 0)

			h.mustTake()

			if adoptions := h.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Branch != tc.branch {
				t.Fatalf("the take's adoption names the branch %q, want the delivery's, %q", adoptions[0].Branch, tc.branch)
			}
		})
	}
}
