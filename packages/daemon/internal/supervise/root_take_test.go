package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A root's exit ends its phase as a suspension does, so a task still pending with no turn of it
// started — taken, its turn still to come — is retired with it: the next resume starts with its
// new phase's task, never the finished one's. That holds whether or not the runtime could suspend
// the process.
func TestARootsExitRetiresItsPhasesTaskWhoseTurnHasNotStarted(t *testing.T) {
	for _, failSuspend := range []bool{false, true} {
		name := "suspend ok"
		if failSuspend {
			name = "suspend fails"
		}
		t.Run(name, func(t *testing.T) {
			h := newTakeHarnessOf(t, rootClaim())
			h.reach(StateReady)
			// A phase's task, which is what the exit retires: a task of no phase is nobody's to
			// end here (TestAnOperatorsTaskSurvivesASuspensionAndGoesOnResume).
			h.must(RequestDeliver{Claim: rootToken, Task: "the task", Phase: phase.Implementing})
			h.wantPrompts(1)
			if stored, ok := h.store.delivery(rootToken); !ok || !stored.awaitsStart() {
				t.Fatalf("stored delivery %+v (ok=%v), want it taken and its turn still to come", stored, ok)
			}
			if failSuspend {
				h.rt.FailSuspend(errBoom)
			}

			h.must(RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"})

			h.wantState(StateSuspended)
			if p := h.claim().Pending; p != nil {
				t.Errorf("pending %+v, want the task whose turn had not started retired with the root's exit", p)
			}
			if d, ok := h.store.delivery(rootToken); ok {
				t.Errorf("stored delivery %+v, want it retired", d)
			}
		})
	}
}
