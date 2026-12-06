package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A close the daemon queued (record.PendingClose) lands when Dispatch shows the issue done
// (closeLanded), whatever phase the issue stands in by then, and an issue of a run of today's line
// (runTodaysLineTo), whose sign-off moves it into retro, may stand in its retro with the retro's
// agent at work. The close decides what it owes the retro of its run on the issue as it stands in
// that phase, before it writes phase done (retroAtClose), so the running retro keeps
// its turn as at a person's done (c13 of TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro):
// the retro's agent is spared and no IssueSuspend takes its pod, the run's record opens the retro
// after the close on the running retro, with the implementer's retro entry and a bound 24 hours
// after the retro's step row started, no start of a retro is queued, and nothing of the retro's
// step row starts or ends. The close is close_root's and the merge's, each queued by the engine's
// own write of it (writeClose) on the root standing in its retro, as the call or the merge queues
// it once its own checks pass.
func TestADaemonsCloseThatLandsDuringARunningRetroKeepsIt(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{closeKindRoot, closeKindMerge} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.runTodaysLineTo(t, "LEGION-208", phase.Retro)
			deliverRetro(t, r.pool, "LEGION-208", 1)
			started := retroStartedAt(t, r.pool, "LEGION-208")
			onStored(t, r.pool, r.engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return r.engine.writeClose(ctx, tx, issue, kind, "the close lands while the retro runs")
			})
			issueStandsIn(t, r.pool, "LEGION-208", phase.Retro)

			r.at(2 * time.Hour)
			mark := r.mark(t)
			r.landsClose(t, "LEGION-208")

			supervises := supervisesSince(t, r.pool, "LEGION-208", mark)
			if starts := append(retroStartsOf(supervises), phaseStartsOf(supervises, phase.Retro)...); len(starts) != 0 {
				t.Fatalf("starts of the root's retro since its close landed = %+v, want none: the running retro keeps its turn", starts)
			}
			if starts, ends, _ := retroStepsSince(t, r.pool, "LEGION-208", mark); len(starts) != 0 || len(ends) != 0 {
				t.Fatalf("the running retro's step row at the close: starts %+v, ends %+v; want neither: the retro keeps its turn and its row", starts, ends)
			}
			assertSpared(t, r.pool, "LEGION-208", mark, claim.RoleImplementer)
			assertRunRetroOpen(t, r.pool, "LEGION-208", 1, treeRoleToken(t, "LEGION-208", claim.RoleImplementer), started.Add(RetroAfterCloseBound), mark)
			var entry int64
			if err := r.pool.QueryRow(t.Context(), `select entry from phases where issue = 'LEGION-208' and role = 'implementer'`).Scan(&entry); err != nil {
				t.Fatalf("read the implementer's phases row of the root: %v", err)
			}
			if row, _ := runRetroOf(t, r.pool, "LEGION-208", 1); entry == 0 || row.entry != entry {
				t.Fatalf("the run_retros row of the root names entry %d, want the implementer's retro entry %d: the running retro's completion is taken on it",
					row.entry, entry)
			}
		})
	}
}
