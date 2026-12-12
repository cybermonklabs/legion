package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Losing a key's session on its first step loses the context its later steps would resume too.
// The contrast is an unkeyed step, whose agent has no later step.
func TestAKeyedAgentThatLosesItsSessionOnItsFirstStepIsToldItsLaterStepsRunFresh(t *testing.T) {
	t.Parallel()
	const detail = "the session ses-abc this claim recorded is in no session store the runtime could resume it from"
	const later = "Each later step of that agent runs in the fresh session."
	const key = "LEGION-208"
	implementer := claim.Token("legion-legion-legion-208-implementer")
	for _, tc := range []struct {
		name  string
		steps []string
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
			seedSessionPlan(t, pool, key, phase.Implementing, tc.steps...)
			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:"+string(implementer)+":2", intake.SessionLost{
				Issue: key, Role: claim.RoleImplementer, Claim: implementer, Detail: detail,
			}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the lost session: %v", err)
			}
			reason := noticeKindReasons(t, pool, key)["session-lost"]
			if reason == "" || tc.step != "" && !strings.Contains(reason, tc.step) {
				t.Fatalf("the owner was told %q, want it to say %q", reason, tc.step)
			}
			if told := strings.Contains(reason, later); told != tc.later {
				t.Fatalf("the owner was told %q; later steps run fresh = %t, want %t", reason, told, tc.later)
			}
		})
	}
}
