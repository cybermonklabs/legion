package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// dropPlanRows deletes every plan row of key, as the way back of the release whose owner's plan
// picks the steps drops the three tables (the roles of a plan go with its versions, on delete
// cascade). The runs keep their task identity, which names no plan row (record.TaskID).
func dropPlanRows(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
		if _, err := pool.Exec(t.Context(), "delete from "+table+" where issue = $1", key); err != nil {
			t.Fatal(err)
		}
	}
}

// assertOwnersSlotCredentials fails unless each of rows is a supervise slot_credential of issue's
// owner, its own architect (record.OwnerClaim), in issue's tree at issue's generation.
func assertOwnersSlotCredentials(t *testing.T, rows []record.SuperviseRequest, issue record.Issue) {
	t.Helper()
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Op != "slot_credential" || row.Claim != owner || row.Role != claim.RoleArchitect || row.Tree != issue.Tree || row.Generation != issue.Generation {
			t.Fatalf("the slot_credential row %+v, want one of the owner %s, the architect, in the tree %s at generation %d", row, owner, issue.Tree, issue.Generation)
		}
	}
}

// The end of a step its owner ran gives the owner's slot its own App back at once where the step
// acted as another App: on `implementer:owner tester:owner`, the gate's opening, which ends no step,
// queues no supervise slot_credential, and the owner's report of step 1 ends the owner's implementer
// step, which acts as the implement App, and queues one, of the owner's claim, the architect's role,
// in the issue's tree, though the owner's next step starts in the same move. The owner's report of
// step 2 ends its tester step, which acts as the review App, the owner's own (appauth.AppRoleFor),
// and queues none: its slot held its own App through that step.
func TestTheEndOfAnOwnersStepGivesItsSlotItsOwnApp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "tester:owner")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	written := func(t *testing.T, want int) {
		t.Helper()
		rows := superviseRowsOf(t, pool, root.Key, "slot_credential")
		if len(rows) != want {
			t.Fatalf("%s's outbox holds the slot_credential rows %+v, want %d", root.Key, rows, want)
		}
		assertOwnersSlotCredentials(t, rows, root)
	}
	written(t, 0)

	ownerReportsStep1(t, pool, engine, root.Key)
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
	written(t, 1)

	mustTake(t, "the owner's report of step 2", featureReport(t, pool, engine, "tested", root.Key, "a", claim.RoleTester, 2, "pass", stepHead))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Testing {
		t.Fatalf("%s still stands in testing after the owner's report of its tester step: this case proves nothing", root.Key)
	}
	written(t, 1)
}

// Every end of an owner's step queues the write of the owner's slot back to its own App, the end
// off its walk that the write-back once skipped among them: a run whose plan rows the way back of a
// rollback dropped while the owner's step ran ends off its walk at the next settle (endOffWalk),
// keeping the identity of the run its start opened, with one slot_credential of the owner. A run
// with no plan rows stands where its tasks put it (workflow's derivedStanding), so once the rows are
// gone the issue stands at admitted, where no move of a task runs (a run with no plan rows holds no
// task to move), and the next fact is the workflow's write of the issue as it stands
// (Engine.WriteIssue), whose settle ends task a's run.
//
// The control: the off-walk end that queued none left the slot holding the step's App.
func TestEveryEndOfAnOwnersStepGivesItsSlotItsOwnApp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	original := featureRun(t, pool, engine, root.Key, "a", 1)
	dropPlanRows(t, pool, root.Key)
	rebooted(t, pool)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.WriteIssue(ctx, tx, issue)
	})
	if run := featureRun(t, pool, engine, root.Key, "a", 1); run.Ref != original.Ref || run.Mark != record.RunEnded {
		t.Fatalf("the run of task a's step 1 = %+v, want the run its start opened, %+v, ended off its walk", run, original.Ref)
	}
	rows := superviseRowsOf(t, pool, root.Key, "slot_credential")
	if len(rows) != 1 {
		t.Fatalf("%s's outbox holds the slot_credential rows %+v, want one of its owner", root.Key, rows)
	}
	assertOwnersSlotCredentials(t, rows, root)
}

// The end of the owner's retro gives the owner's slot its own App back, as the end of each of its
// steps does: on `implementer:owner reviewer` the owner's retro is done as the implementer, whose
// step was the owner's (record.OwnerActOfRun), so its slot holds the implement App through the
// retro, and the retro's report, beside the merge the reviewer's approval started on this line
// (Walk.RetroBesideMerge), queues one more supervise slot_credential of the owner's claim. It does
// so too where the way back of a rollback dropped the plan rows while the retro ran, so the retro
// ends off its walk (endOffWalk). The controls: on `implementer reviewer` the implementer does the
// retro, whose end queues none, since the owner's slot was never written for it; and on
// `acceptance:owner` alone the owner does the retro as itself, so its slot keeps its own App
// through the retro and the retro's end queues none either.
func TestTheEndOfTheOwnersRetroGivesItsSlotItsOwnApp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		steps   []string
		dropped bool
		queued  int
	}{
		{name: "the owner's retro of its own implementer step", steps: []string{"implementer:owner", "reviewer"}, queued: 1},
		{name: "the same retro, its plan rows dropped while it ran", steps: []string{"implementer:owner", "reviewer"}, dropped: true, queued: 1},
		{name: "control: the retro of a fresh implementer", steps: []string{"implementer", "reviewer"}},
		{name: "control: the owner's retro of acceptance:owner alone", steps: []string{"acceptance:owner"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if tc.steps[0] == "acceptance:owner" {
				assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(1))
				move(t, pool, engine, root.Key, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
			} else {
				if tc.steps[0] == "implementer:owner" {
					ownerReportsStep1(t, pool, engine, root.Key)
				} else {
					move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
				move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			retro := featureRun(t, pool, engine, root.Key, "a", 0)
			before := len(superviseRowsOf(t, pool, root.Key, "slot_credential"))
			if tc.dropped {
				dropPlanRows(t, pool, root.Key)
				rebooted(t, pool)
			}
			report := intake.RetroReport{Issue: root.Key, Claim: retro.Claim, Generation: retro.Ref.Generation(),
				PlanRating: record.PlanRating{Rating: 4, Reason: "The steps fit the work."}}
			mustTake(t, "the retro's report", applyFacts(t, pool, engine)(fmt.Sprint("retro-", tc.dropped), report))
			rows := superviseRowsOf(t, pool, root.Key, "slot_credential")
			if len(rows) != before+tc.queued {
				t.Fatalf("%s's outbox holds the slot_credential rows %+v after its retro ended, %d before it, want %d more", root.Key, rows, before, tc.queued)
			}
			assertOwnersSlotCredentials(t, rows[before:], root)
		})
	}
}
