package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// S5 (INFRA-3570): a run with no plan rows is its one task "", on today's line (the engine's
// noPlanScope, the workflow core's load), and the recheck of that task's merge (recheckMerges)
// names task "". LEGION-208 stands in merging, its own #42 open, and its run's plan rows are
// deleted, so the run holds none. #42 merges to main while a hold of the issue's close stands:
// this process's boot, still to apply, or the open link acme/deploy#6990. The door that clears
// that hold, the boot's fact or the link's merge, takes #42's merge and stands the issue in
// verifying at testing.
//
// Controls: the same merge with no hold, which GitHub's merge event takes at once; and the same
// doors over the run's plan rows kept (the default plan the seed writes), which take the merge of
// the plan's one task.
//
// The faults it catches: a recheck that reads task "" as the workflow core's issue-final decision
// (of an issue none of whose tasks stands at its merge), under which the task of a run with no plan
// rows, at its merge with its own pull request merged, takes nothing at the boot or the link's
// merge, and the issue stands in merging; and an engine that reads that task's merge wait on its
// derived standing, admitted (TaskScope.awaitsMerge), not where the core's loader places it, under
// which GitHub's merge event fails on the core's take ("the task stands at admitted, not at its
// merge") and the boot and the link ask the core nothing, so the issue stands in merging.
func TestTheDoorThatClearsAHoldTakesTheMergeOfARunWithNoPlanRows(t *testing.T) {
	t.Parallel()
	const boot = "s5-no-plan-rows-boot"
	for _, tc := range []struct {
		name string
		// planRows keeps the run's plan rows; hold is the hold of the close while #42 merges: "boot",
		// "link" or none.
		planRows bool
		hold     string
	}{
		{name: "no-plan-rows/the-boot", hold: "boot"},
		{name: "no-plan-rows/the-link", hold: "link"},
		{name: "no-plan-rows/no-hold"},
		{name: "plan-rows/the-boot", planRows: true, hold: "boot"},
		{name: "plan-rows/the-link", planRows: true, hold: "link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			if !tc.planRows {
				// The rows of the run's plan go with its version (plan_tasks, plan_steps and
				// plan_roles cascade from issue_plans).
				execSQL(t, pool, "delete from issue_plans where issue = $1 and generation = $2", root.Key, int64(root.Generation))
			}
			var versions, tasks int
			if err := pool.QueryRow(t.Context(), `select (select count(*) from issue_plans where issue = $1 and generation = $2),
				(select count(*) from plan_tasks where issue = $1 and generation = $2)`, root.Key, int64(root.Generation)).Scan(&versions, &tasks); err != nil {
				t.Fatalf("count the plan rows of %s: %v", root.Key, err)
			}
			if (versions == 0) == tc.planRows || (tasks == 0) == tc.planRows {
				t.Fatalf("premise: %s's run holds %d plan versions and %d plan tasks, want plan rows %t", root.Key, versions, tasks, tc.planRows)
			}
			apply := applyFacts(t, pool, engine)
			switch tc.hold {
			case "boot":
				engine.AwaitBoot("api", boot)
			case "link":
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			}
			mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			switch tc.hold {
			case "boot":
				stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 while the boot holds the close")
				mustSpend(t, "the boot", apply(boot, intake.DaemonBooted{Boot: 1}))
			case "link":
				stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 while "+linkedPR+" holds the close")
				mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
			}
			closedDone(t, pool, root.Key, "the door that cleared the last hold of #42's merge")
		})
	}
}
