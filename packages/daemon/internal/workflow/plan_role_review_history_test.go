package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// Review history belongs to an agent on one task, not to a place that another agent can reuse.
// A different agent's earlier review is distinct from the entering agent's own earlier review.
func TestReviewHistoryFollowsTheAgentWithinItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		firstType   plan.Type
		secondTask  string
		secondSteps []string
		thirdSteps  []string
		wantOwn     string
		wantOther   string
	}{
		{
			name:      "a same-place swap names the earlier agent's review separately",
			firstType: plan.TypeReview, secondTask: "a",
			secondSteps: []string{"implementer", "critic:two"}, wantOther: stepCommitX,
		},
		{
			name:      "the first agent returns to the same place with its own history",
			firstType: plan.TypeReview, secondTask: "a",
			secondSteps: []string{"implementer", "critic:two"},
			thirdSteps:  []string{"implementer", "critic:one"}, wantOwn: stepCommitX,
		},
		{
			name:      "a reused place takes the entering agent's newer review at another place",
			firstType: plan.TypeReview, secondTask: "a",
			secondSteps: []string{"implementer", "tester", "critic:two"},
			thirdSteps:  []string{"implementer", "critic:two"}, wantOwn: stepCommitY,
		},
		{
			name:      "a new task inherits no review from another task",
			firstType: plan.TypeReview, secondTask: "b",
			secondSteps: []string{"implementer", "tester", "critic:one"},
		},
		{
			name:      "an implicit own claim receives a numbered agent's earlier review",
			firstType: plan.TypeTesting, secondTask: "a",
			secondSteps: []string{"implementer", "tester", "critic:two"},
			thirdSteps:  []string{"implementer", "tester", "tester", "critic:one"}, wantOther: stepCommitY,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			startReview := func(version int, task string, typ plan.Type, commit string, steps ...string) record.PhaseRow {
				t.Helper()
				given := ownersPlan(t, root.Key, root.Generation, version,
					givenTask(t, fmt.Sprintf("Build and review revision %d.", version), steps...))
				given.Plan.Tasks[0].ID = task
				given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Review the change."}}
				mustTake(t, "the updated critic plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, version), given))
				if version == 1 {
					move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				}
				reportsAtEntry(t, pool, engine, fmt.Sprintf("implement-%d", version), root.Key, root.Generation,
					claim.RoleImplementer, "", commit, 0)
				for i := 1; i < len(steps)-1; i++ {
					tester := roleRowOf(t, pool, engine, root.Key, claim.RoleTester)
					token := tester.Claim
					if token == "" {
						token = claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))
					}
					id := fmt.Sprintf("tester-%d-%d", version, i)
					testedAs(t, pool, engine, root.Key, commit, true)
					mustTake(t, "tester pass", applyFacts(t, pool, engine)(id, intake.HandoffComplete{
						Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester, Claim: token,
						Commit: commit, Entry: tester.Entry, HandoffRecord: id, HandoffVersion: 1, StatesSerial: new(int64(0)),
					}))
				}
				return roleRowOf(t, pool, engine, root.Key, "critic")
			}
			first := startReview(1, "a", tc.firstType, stepCommitW, "implementer", "critic:one")
			reportsAtEntry(t, pool, engine, "first-review", root.Key, root.Generation, "critic", "fail", stepCommitX, first.Entry)
			mustTake(t, "stop before changing agents", applyFacts(t, pool, engine)("stop-first", ownersStop(t, root, "a")))
			latest := startReview(2, tc.secondTask, plan.TypeReview, stepCommitY, tc.secondSteps...)
			if tc.thirdSteps != nil {
				reportsAtEntry(t, pool, engine, "second-review", root.Key, root.Generation, "critic", "fail", stepCommitY, latest.Entry)
				mustTake(t, "stop before returning an agent", applyFacts(t, pool, engine)("stop-second", ownersStop(t, root, tc.secondTask)))
				latest = startReview(3, tc.secondTask, plan.TypeReview, stepCommitY, tc.thirdSteps...)
			}
			if latest.ReviewedHead != tc.wantOwn {
				t.Errorf("the entering agent's own reviewed head = %q, want %q: task %s, claim %q", latest.ReviewedHead, tc.wantOwn, latest.StepTask, latest.Claim)
			}
			for _, commit := range []string{stepCommitX, stepCommitY} {
				if got, want := strings.Contains(latest.EntryTask, reviewround.CommitSentence(commit)), commit == tc.wantOwn; got != want {
					t.Errorf("the entering agent's own review sentence for %s = %t, want %t: %s", commit, got, want, latest.EntryTask)
				}
			}
			if tc.wantOther != "" && !strings.HasSuffix(latest.EntryTask, reviewround.AnotherAgentsSentence(tc.wantOther)) {
				t.Errorf("the entering agent was not told the distinct earlier agent's review %s: %s", tc.wantOther, latest.EntryTask)
			}
			if tc.secondTask == "b" && strings.Contains(latest.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
				t.Errorf("task b was given another task's earlier review: %s", latest.EntryTask)
			}
		})
	}
}
