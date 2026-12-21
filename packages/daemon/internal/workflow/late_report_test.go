package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// reportOf is role's completion of its step of LEGION-208 at generation 1 under token, naming the
// handoff record handoff ("" names none).
func reportOf(role claim.Role, token claim.Token, handoff string) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: role, Claim: token, Summary: "the late report", HandoffRecord: handoff, HandoffVersion: 1}
}

// reported is what a refused report must leave as it found, or with its one write: the issue, its
// task where it has plan rows, the reporting role's phases row and the number of outbox rows.
type reported struct {
	issue  record.Issue
	task   *record.PlanTask
	row    record.PhaseRow
	outbox int
}

func reportedOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, planned bool) reported {
	t.Helper()
	now := reported{issue: issueOf(t, pool, engine, key), row: roleRowOf(t, pool, engine, key, role), outbox: outboxRows(t, pool)}
	if planned {
		task := taskOf(t, pool, engine, key)
		now.task = &task
	}
	return now
}

// assertLateReport fails unless result is the 409 code whose message is want, and the issue, its
// task and the outbox stand as before, and the role's row as before but for LastHandoff, which
// holds handoff where the report named one, so the next run of the step cannot complete on it.
func assertLateReport(t *testing.T, pool *pgxpool.Pool, engine *Engine, role claim.Role, result intake.Result, code, want, handoff string, before reported) {
	t.Helper()
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != code || result.Refusal.Message != want {
		t.Fatalf("the late report = %+v, want 409 %s %q", result.Refusal, code, want)
	}
	expected := before
	if handoff != "" {
		expected.row.LastHandoff = handoff
	}
	if after := reportedOf(t, pool, engine, before.issue.Key, role, before.task != nil); !reflect.DeepEqual(after, expected) {
		t.Fatalf("the refused late report changed %s:\n want %+v\n got  %+v", before.issue.Key, expected, after)
	}
}

// The tail every refusal of a late report ends with where the report names a handoff record.
const usedTail = " Its handoff record counts as used, so the next run of this step writes a handoff of its own."

// For an issue with plan rows, the first report of a run an event ended is taken: it moves
// nothing, and the next run of the step cannot complete on its handoff record (HANDOFF_NOT_NEW).
// A report of a step whose task was stopped there is refused, and the answer says why and what to
// do (TASK_STOPPED, by its owner or because a failed step had no step to return to). The refusal
// moves nothing and writes only the report's handoff record as the role's last one, so the next
// run of the step cannot complete on it either. Its text does not name how the run ended: the
// step record Dispatch holds does (dispatch steps). A report of a task whose issue left the
// workflow is refused HANDOFF_NOT_CURRENT_PHASE, and a report of another run
// HANDOFF_STALE_GENERATION.
func TestALateReportIsTakenAfterAnEventAndRefusedAfterAStop(t *testing.T) {
	t.Parallel()
	t.Run("a review that requested changes ended the reviewer's step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
		reviewRequestsChanges(t, pool, engine, root.Key)
		implementing := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, implementing)
		apply := applyFacts(t, pool, engine)

		if result := apply("late", reportOf(claim.RoleReviewer, reviewer, "review-1")); result.Refusal != nil {
			t.Fatalf("the reviewer's first report after the changes request = %+v, want it taken", result.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, implementing)
		if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.HandoffRecord != "review-1" || row.LastHandoff != "review-1" {
			t.Fatalf("the reviewer's row = %+v, want the taken report recorded on it", row)
		}

		// Round 2: the reviewer's completion naming the record of the taken report is refused as
		// a handoff not written anew.
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
		result := apply("round-2", reportOf(claim.RoleReviewer, reviewer, "review-1"))
		want := "the reviewer named handoff record review-1 for its previous phase of LEGION-208; write this phase's handoff with `dispatch handoff-write --issue LEGION-208 --phase review --body-file <file>` before completing"
		if result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_NEW" || result.Refusal.Message != want {
			t.Fatalf("round 2's completion naming the taken report's record = %+v, want HANDOFF_NOT_NEW %q", result.Refusal, want)
		}
	})

	// An issue with plan rows refuses a report of a task whose issue left the workflow as a report
	// of a phase no role works (HANDOFF_NOT_CURRENT_PHASE), and a report of another run as stale
	// (HANDOFF_STALE_GENERATION).
	t.Run("a task whose issue left the workflow is not current, and another run is stale", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		tester := seedPhaseWorker(t, pool, root.Key, claim.RoleTester, "")
		apply := applyFacts(t, pool, engine)

		stale := reportOf(claim.RoleTester, tester, "test-1")
		stale.Generation = 2
		before := reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
		assertLateReport(t, pool, engine, claim.RoleTester, apply("another-run", stale), "HANDOFF_STALE_GENERATION",
			"LEGION-208 is on generation 1 and this completion is generation 2's; the run it reports is over", "", before)

		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			return engine.leave(ctx, tx, *issue, "backlog", "a test")
		})

		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskLeft {
			t.Fatalf("task a after its issue left is %s, want left", task.State)
		}
		before = reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
		assertLateReport(t, pool, engine, claim.RoleTester, apply("left", reportOf(claim.RoleTester, tester, "test-1")), "HANDOFF_NOT_CURRENT_PHASE",
			"the tester does not run phase done of LEGION-208; this completion changed nothing", "", before)
	})
}
