package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed tester step prompts the implementer at the actual return destination,
// not the nearest implementation step before the tester. Distinct unkeyed agents
// make a source-place lookup observably different from the default return.
func TestATestersFailurePromptsTheImplementerAtItsReturnPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		returnTo int
		place    int
		agent    claim.Agent
	}{
		{name: "default return to step 1", place: 1, agent: "implementer"},
		{name: "explicit return to step 3", returnTo: 3, place: 3, agent: "implementer-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine := migratedPool(t), textEngine()
			engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1,
				Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Say what needs changing."}}
			root := stepRoot(t, pool, phase.Admitted)
			mustTake(t, "plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
				ownersPlan(t, root.Key, root.Generation, 1,
					givenTask(t, "Build the widget.", "implementer", "reviewer", "implementer", "tester"))))
			first := agentClaim(t, root.Key, "implementer")
			second := agentClaim(t, root.Key, "implementer-2")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			completesAs(t, pool, engine, claim.RoleImplementer, first, "first-implementation", 1, "head")
			completesAs(t, pool, engine, claim.RoleReviewer, agentClaim(t, root.Key, "reviewer"), "review", 1, "head")
			move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
			completesAs(t, pool, engine, claim.RoleImplementer, second, "second-implementation", 1, "head")
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(4))
			tester := entryOf(t, pool, root.Key, claim.RoleTester)

			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Issue: root.Key, Generation: root.Generation,
				Task: "a", Role: claim.RoleTester, Claim: tester.Claim, Entry: tester.Entry.Entry, Commit: "head",
				Verdict: "fail", ReturnTo: tc.returnTo, Summary: "the implementation needs changing",
				HandoffRecord: "tester-return", HandoffVersion: 1})

			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(tc.place))
			want := agentClaim(t, root.Key, tc.agent)
			prompts := hookPrompts(t, pool)
			if len(prompts) != 1 || prompts[0].Role != claim.RoleImplementer {
				t.Fatalf("the tester's failure prompted %+v, want one implementer at return step %d", prompts, tc.place)
			}
			got, err := record.ClaimOrOwn("legion", root.Key, prompts[0].Role, prompts[0].Claim)
			if err != nil || got != want {
				t.Fatalf("the tester's failure prompted claim %s, want %s at return step %d: %v", got, want, tc.place, err)
			}
			next := entryOf(t, pool, root.Key, claim.RoleImplementer)
			if next.Ref.Position() != tc.place || next.Claim != want || next.Mark != record.RunOpen {
				t.Fatalf("the run after the tester's failure = %+v, want open step %d on the prompted claim %s", next, tc.place, want)
			}
		})
	}
}
