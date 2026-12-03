package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const laterStepsRunFresh = "Each later step of that agent runs in the fresh session."

// seedSessionPlan assigns agent names by the same rule as the daemon's plan writer.
func seedSessionPlan(t *testing.T, pool *pgxpool.Pool, issue string, words ...string) {
	t.Helper()
	steps := make([]plan.Step, 0, len(words))
	for _, word := range words {
		role, key, _ := strings.Cut(word, ":")
		steps = append(steps, plan.Step{Role: role, Key: key})
	}
	seedPlanOfTheReleaseBefore(t, pool, issue, 1, record.PlanSourceOwner, "a", "Build the widget.", false, steps)
}

func TestTheOwnerIsToldWhichAgentLostItsSession(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	const detail = "the session ses-abc this claim recorded is in no session store the runtime could resume it from"
	const lost = ` lost the session it recorded: "` + detail + `". It is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.`
	for _, tc := range []struct {
		name  string
		steps []string
		want  string
	}{
		{"keyed tester", []string{"implementer", "reviewer", "tester:a"}, "The agent tester of LEGION-209, on its tester step," + lost + " " + laterStepsRunFresh},
		{"no plan", nil, "The tester of LEGION-209" + lost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedTestingIssue(t, pool, key)
			if len(tc.steps) > 0 {
				seedSessionPlan(t, pool, key, tc.steps...)
			}

			token := wakeTokenOf(t, key, claim.RoleTester)
			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:"+string(token)+":3", intake.SessionLost{
				Issue: key, Role: claim.RoleTester, Detail: detail,
			}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the lost session: %v", err)
			}

			if reason := noticeKindReasons(t, pool, key)["session-lost"]; reason != tc.want {
				t.Errorf("the owner was told %q, want %q", reason, tc.want)
			}
			if posted := messageBodies(t, pool); len(posted) != 1 || posted[0] != tc.want {
				t.Errorf("the issue was told %q, want %q", posted, tc.want)
			}
		})
	}
}

// The keyed implementer loses its session on its first step. Its claim also runs the retro.
// An otherwise identical plan without that key keeps the role's notice.
func TestAKeyedAgentThatLosesItsSessionOnItsFirstStepIsToldItsLaterStepsRunFresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		implementer string
		later       bool
	}{
		{"keyed implementer", "implementer:a", true},
		{"unkeyed implementer", "implementer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Admitted)
			engine := returnEngine()
			seedSessionPlan(t, pool, root.Key, tc.implementer, "tester", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
			if at := issueAt(t, pool, root.Key); at != phase.Implementing {
				t.Fatalf("first step = %s, want implementing", at)
			}

			token := wakeTokenOf(t, root.Key, claim.RoleImplementer)
			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "session-lost:"+string(token)+":2", intake.SessionLost{
				Issue: root.Key, Role: claim.RoleImplementer, Detail: "the recorded session is in no session store",
			}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the lost session: %v", err)
			}

			reason := noticeKindReasons(t, pool, root.Key)["session-lost"]
			if reason == "" || strings.Contains(reason, laterStepsRunFresh) != tc.later {
				t.Fatalf("the owner was told %q, want later steps named: %t", reason, tc.later)
			}
		})
	}
}
