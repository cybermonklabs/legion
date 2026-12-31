package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestProbeAParkThatMarksTheChildEndsTheGrandchildsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		cause gcLocalCause
		proof gcProof
	}{
		{name: "a person's backlog", cause: gcLocalBacklog},
		{name: "a session's backlog with no role", cause: gcLocalCause{name: "session backlog", status: "backlog", actor: gcManager, marksSelf: true}},
		{name: "the managing parent's park without proof", cause: gcLocalPark, proof: gcProofMissing},
		{name: "the managing parent's park its proof denies", cause: gcLocalPark, proof: gcProofFalse},
		{name: "the proven managing parent's park", cause: gcLocalPark},
	} {
		for _, admitted := range []bool{false, true} {
			handlers := "the engine alone"
			if admitted {
				handlers = "production's handlers"
			}
			t.Run(tc.name+"/"+handlers, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
				r.board.setProof(gcManager, tc.proof)
				move, notices := r.localStop(tc.cause)
				read := r.read
				if admitted {
					read = r.readWithAdmission
				}
				for _, hint := range append([]intake.IssueHint{move}, notices...) {
					read(hint)
				}
				stage := "after " + tc.name + " and its notices, delivered to " + handlers
				got := readIssue(t, r.pool, gcStopped)
				t.Logf("%s: child %+v", stage, got)
				r.requireGrandchildStopped(stage)
			})
		}
	}
}
