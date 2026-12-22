package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// The reviewer of a tester+reviewer join works its run at its own place 3, and that run stands at
// the join's phase, testing, beside the tester's at place 2 (StepStands), so a wait the reviewer
// declares while checks run stands (WaitEndCause gives no cause), as the tester's does:
// declare_wait refuses with WAIT_NOT_OPEN_PHASE exactly where a cause other than a fresh session
// stands (workflow's waitDeclared). Once the reviewer's own report is taken, its step no longer
// stands. A serial reviewer, once the task stands at the reviewer's step, stands at reviewing as
// before.
func TestAWaitOfAJoinsLaterStepStandsAtTheJoinsPhase(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	const key = "LEGION-811"
	issue := issueFixture(key)
	issue.Phase, issue.Generation = phase.Testing, 1
	v, tasks, steps := joinedPlan(key, 1)
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		seedAt(t, tx, issue, phase.Testing)
		open, err := records.OpenRuns(ctx, tx, []string{key})
		must(t, err)
		for _, run := range open {
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
			must(t, err)
		}
		task := taskOf(t, tx, key, 1, plan.DefaultTask).ID
		tester, err := claim.NewToken("legion", key, claim.RoleTester)
		must(t, err)
		reviewer, err := claim.NewToken("legion", key, claim.RoleReviewer)
		must(t, err)
		started := make(map[claim.Token]Run)
		for _, item := range []struct {
			place int
			token claim.Token
		}{{2, tester}, {3, reviewer}} {
			place := TaskPlace{Kind: PlaceStep, Position: item.place}
			run, err := records.StartRun(ctx, tx, task, place, runStart(place.StepPlace(plan.DefaultTask), item.token, planGivenAt))
			must(t, err)
			started[item.token] = run
		}
		cause := func(token claim.Token) string {
			t.Helper()
			stored, err := records.Issue(ctx, tx, key)
			must(t, err)
			run, found, err := records.Run(ctx, tx, started[token].Ref)
			must(t, err)
			if !found {
				t.Fatalf("the run of %s at %+v is not recorded", token, started[token].Ref)
			}
			got, err := WaitEndCause(ctx, records, tx, *stored, run)
			must(t, err)
			return got
		}
		if got := cause(tester); got != "" {
			t.Fatalf("the wait of the join's tester ends for %q, want it standing", got)
		}
		if got := cause(reviewer); got != "" {
			t.Fatalf("the wait of the join's reviewer at its own place 3 ends for %q, want it standing at the join's phase, testing", got)
		}
		must(t, records.ReportJoinedStep(ctx, tx, key, 1, plan.DefaultTask, 3, 0))
		if got := cause(reviewer); got != "step no longer open" {
			t.Fatalf("the wait of the join's reviewer after its report was taken ends for %q, want %q", got, "step no longer open")
		}
		must(t, records.MoveTask(ctx, tx, task, TaskPlace{Kind: PlaceStep, Position: 3}, TaskRunning))
		if got := cause(reviewer); got != "" {
			t.Fatalf("the wait of a serial reviewer at reviewing ends for %q, want it standing", got)
		}
	})
}
