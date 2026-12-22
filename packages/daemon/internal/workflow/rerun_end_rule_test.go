package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The engine's end rule keeps the run of the stale step that runs again in place while a task
// stands at its merge (runOverByStanding, through rerunsAt), as the workflow core's runOver does
// (CHECK's S3OnMain finding of 2026-12-20 11:25Z; Main's ruling). The engine judges the runs of the
// members of a lingering tree that the core does not settle in the fact (settleRuns, from
// settleBeside). LEGION-209 stands at its merge under LEGION-208, which parks, so the tree lingers
// and LEGION-209's merge can land in that linger. Its reviewer's step at 4 runs again in place: its
// run is open and plan_tasks.reruns is {4}. settleRuns, the engine's own entry, then judges
// LEGION-209's runs and keeps the run at 4 open. Its control: the same open run with no reruns is
// over and ended. In both cases the merge's run stays open, so the merge can land and the linger
// clause plays no part.
func TestTheEngineEndRuleKeepsTheRerunsOpenRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		reruns []int64
		kept   bool
	}{
		{"the reviewer's step at 4 runs again in place at the merge", []int64{4}, true},
		{"control: no reruns, so the run at 4 is over", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Reviewing)
			seedAt(t, pool, root, phase.Reviewing)
			engine := stepEngine(nil)
			mergingChild(t, pool, engine)
			apply := applyFacts(t, pool, engine)
			apply("park-root", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: "root", Rank: "U"})
			if open := openRunsOf(t, pool, "LEGION-209"); !slices.Contains(open, "merge:0") {
				t.Fatalf("after the park LEGION-209's open runs are %v; want its merge open, as a merge that can land in the linger stays", open)
			}
			reviewer := record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: 4}
			seedRunAt(t, pool, "LEGION-209", 3, reviewer, wakeTokenOf(t, "LEGION-209", claim.RoleReviewer), record.RunEntry{Entry: 2}, stepClock, true)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().SetTaskReruns(t.Context(), tx, "LEGION-209", 3, defaultTask, c.reruns, "")
			})
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				runs, err := factRunsOf(ctx)
				if err != nil {
					return err
				}
				return engine.settleRuns(ctx, tx, runs, []string{"LEGION-209"})
			})
			open := openRunsOf(t, pool, "LEGION-209")
			if slices.Contains(open, "step:4") != c.kept || !slices.Contains(open, "merge:0") {
				t.Fatalf("after the engine's settleRuns LEGION-209's open runs are %v; want the run at step 4 kept %v and the merge open", open, c.kept)
			}
		})
	}
}
