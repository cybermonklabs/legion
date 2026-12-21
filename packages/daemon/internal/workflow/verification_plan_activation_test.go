package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPlanActivationQueuesAnApprovedVerificationRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		wait, allMerge, later bool
	}{
		{name: "recorded issue"},
		{name: "first step carries a waiting plan", wait: true},
		{name: "every task merges", allMerge: true},
		{name: "first step carries a plan in which every task merges", wait: true, allMerge: true},
		{name: "a later version makes another task nonmerging", later: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			apply := applyFactsRaw(t, pool, engine)
			approval := stepApproval(root.Key, "verification-md", 2, record.EventMark{Seq: 2})
			apply("approval before plan is in force", approval)
			assertReads := func(label string, want int) {
				t.Helper()
				if got := outboxKindCount(t, pool, root.Key, record.OutboxKindVerificationBranchesRead); got != want {
					t.Fatalf("%s queued %d approved Verification reads, want %d", label, got, want)
				}
			}

			a := block("a", "")
			a.Merges = tc.allMerge
			generation := root.Generation
			if tc.wait {
				generation = 0
			}
			given := laterVersion(t, root.Key, generation, 1, a, block("b", "", "a"))
			mustTake(t, "give the plan", apply("give the plan", given))
			if tc.wait {
				assertReads("giving the waiting plan", 0)
				firstStepRaw(t, pool, engine, root.Key)
			}
			if tc.allMerge {
				assertReads("taking the plan", 0)
				return
			}
			assertReads("taking the plan", 1)
			if got := noticesOf(t, pool, root.Key, record.VerificationBranchEntryNotice); len(got) != 0 {
				t.Fatalf("notices before the queued read: %+v, want none", got)
			}
			if !tc.wait {
				mustTake(t, "give the same plan again", apply("give the same plan again", given))
				assertReads("giving the same plan again", 1)
			}
			if tc.later {
				next := laterVersion(t, root.Key, generation, 2, a, block("b", "", "a"), block("c", "", "b"))
				next.Held = intake.HeldPlan{ArtifactID: given.Plan.ArtifactID, Version: given.Plan.Version}
				mustTake(t, "give the later plan", apply("give the later plan", next))
				assertReads("taking the later plan", 2)
			}
		})
	}
}
