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
// the implementer's agent has no key and no later step, and the notice says nothing of one.
//
// The fault it catches is a notice that tells of later steps only where the name of the claim's
// agent differs from the role of its step (its control: sessionLost reading the agent as keyed only
// where agent != claim.Agent(fact.Role), under which the keyed case fails and its contrast passes).
func TestAKeyedAgentThatLosesItsSessionOnItsFirstStepIsToldItsLaterStepsRunFresh(t *testing.T) {
	t.Parallel()
	const detail = "the session ses-abc this claim recorded is in no session store the runtime could resume it from"
	const later = "Each later step of that agent runs in the fresh session."
	const key = "LEGION-208"
	implementer := claim.Token("legion-legion-legion-208-implementer")
	for _, tc := range []struct {
		name  string
		steps []string
		// step is what the notice says of the agent's step, "" where it names no agent.
		step  string
		later bool
	}{
		{name: "key a's agent on its implementer step, with the tester's step still to run", steps: []string{"implementer:a", "tester:a", "reviewer"},
			step: "The agent implementer of " + key + ", on its implementer step, lost the session it recorded", later: true},
		{name: "control: the implementer on a step of no key", steps: []string{"implementer", "tester", "reviewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSessionIssue(t, pool, key, phase.Implementing)
			seedSessionPlan(t, pool, key, tc.steps...)
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 1})

			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:"+string(implementer)+":2", intake.SessionLost{
				Issue: key, Role: claim.RoleImplementer, Claim: implementer, Detail: detail,
			}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the lost session: %v", err)
			}

			reason := noticeKindReasons(t, pool, key)["session-lost"]
			if reason == "" {
				t.Fatalf("the owner was told nothing of the lost session of %s", implementer)
			}
			if tc.step != "" && !strings.Contains(reason, tc.step) {
				t.Fatalf("the owner was told %q, want it to say %q", reason, tc.step)
			}
			if told := strings.Contains(reason, later); told != tc.later {
				t.Fatalf("the owner was told %q; that it says each later step of the agent runs in the fresh session = %t, want %t", reason, told, tc.later)
			}
		})
	}
}
