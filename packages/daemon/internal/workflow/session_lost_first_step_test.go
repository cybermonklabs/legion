package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A keyed agent that loses its session on the first step of its key is a keyed agent all the same
// (dispatch://INFRA-4112 R4): the owner is told that each later step of that agent runs in the
// fresh session. In the plan `implementer:a tester:a reviewer`, key a's agent is `…-implementer`,
// the name of its first step's role. It loses its session on that step, and the tester's step,
// which the same agent runs next, then starts in the fresh session, with none of the
// implementer's turns. The owner gave key a to both steps so that the tester's step keeps those
// turns, so the owner must learn that it will not. The control is `implementer tester reviewer`:
// the implementer's agent has no later step, and the notice says nothing of one.
func TestAKeyedAgentThatLosesItsSessionOnItsFirstStepIsToldItsLaterStepsRunFresh(t *testing.T) {
	t.Parallel()
	const detail = "the session ses-abc this claim recorded is in no session store the runtime could resume it from"
	const later = "Each later step of that agent runs in the fresh session."
	implementer := seededClaim(t, claim.RoleImplementer)
	for _, tc := range []struct {
		name  string
		steps []string
		later bool
	}{
		{name: "key a's agent on its implementer step, with the tester's step still to run", steps: []string{"implementer:a", "tester:a", "reviewer"}, later: true},
		{name: "control: the implementer on a step of no key", steps: []string{"implementer", "tester", "reviewer"}, later: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), tc.steps...)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 1})

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:"+string(implementer)+":2", intake.SessionLost{
				Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Detail: detail,
			}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the lost session: %v", err)
			}

			reason := noticeKindReasons(t, pool, "LEGION-208")["session-lost"]
			if reason == "" {
				t.Fatalf("the owner was told nothing of the lost session of %s", implementer)
			}
			if told := strings.Contains(reason, later); told != tc.later {
				t.Fatalf("the owner was told %q; that it says each later step of the agent runs in the fresh session = %t, want %t", reason, told, tc.later)
			}
		})
	}
}
