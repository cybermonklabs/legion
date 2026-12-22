package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedEndedReview records the old run without sending a completion or a GitHub review.
func seedEndedReview(t *testing.T, pool *pgxpool.Pool, root record.Issue, place record.StepPlace, verdict string) intake.HandoffComplete {
	t.Helper()
	seedRunClaim(t, pool, root.Key, claim.RoleReviewer, root.Generation, "working", "", "ses-reviewer")
	run := seedRunAt(t, pool, root.Key, root.Generation, place, wakeTokenOf(t, root.Key, claim.RoleReviewer),
		record.RunEntry{Entry: 1, Task: "Review the implementation."}, stepClock, true)
	var ended record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		ended, found, err = record.NewStore().EndRun(t.Context(), tx, run.Ref, "head")
		if err == nil && (!found || ended.Mark != record.RunEnded || ended.EndCommit != "head") {
			t.Fatalf("the prior review run = %+v, want it ended at head", ended)
		}
		return err
	})
	return reviewCompletionOfRun(root.Key, ended, ended.EndCommit, verdict)
}

// A stored default join can already have ended before the daemon receives the reviewer's report.
func defaultWithEndedReview(t *testing.T, pool *pgxpool.Pool, position int, verdict string) intake.HandoffComplete {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedJoinedDefaultPlan(t, pool, root.Key, root.Generation)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		id := storedTaskID(t, tx, records, root.Key, root.Generation, defaultTask)
		return records.MoveTask(t.Context(), tx, id, stepPlace(position), record.TaskRunning)
	})
	standAsRows(t, pool, root.Key)
	return seedEndedReview(t, pool, root, stepPlace(4).StepPlace(defaultTask), verdict)
}

// ownerAtReviewing stands the owner's serial plan at its reviewer step.
func ownerAtReviewing(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "acceptance:owner")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	return root
}

// startCounts is how many starts of each phase worker key's outbox holds.
func startCounts(t *testing.T, pool *pgxpool.Pool, key string) map[claim.Role]int {
	t.Helper()
	counts := map[claim.Role]int{}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		counts[role] = len(roleStartsOf(t, pool, key, role))
	}
	return counts
}

// reportsAt is the reports the writes of step place of key name, in their order.
func reportsAt(t *testing.T, pool *pgxpool.Pool, key string, place int) []string {
	t.Helper()
	var reports []string
	for _, w := range writesAt(stepWrites(t, pool, key), record.PlaceStep, place) {
		if w.Report != nil {
			reports = append(reports, w.Task+":"+*w.Report)
		}
	}
	return reports
}

func assertFirstReportTaken(t *testing.T, pool *pgxpool.Pool, engine *Engine, report intake.HandoffComplete, at phase.Phase, position int) {
	t.Helper()
	key := report.Issue
	run := entryOf(t, pool, key, claim.RoleReviewer)
	if run.Mark != record.RunEnded || run.Claim != report.Claim || run.Entry.Entry != report.Entry || run.EndCommit != report.Commit {
		t.Fatalf("the late report %+v does not match its ended run %+v", report, run)
	}
	before := roleRowOf(t, pool, engine, key, claim.RoleReviewer)
	if before.Completed() || before.HandoffRecord != "" {
		t.Fatalf("the prior review already has a report: %+v", before)
	}
	approval := recordedPR(t, pool, key).Approval
	starts := startCounts(t, pool, key)
	assertWalksAt(t, pool, engine, key, at, stepPlace(position))
	mustTake(t, "the reviewer's first report of the ended run", complete(t, pool, engine, "first-report", report))
	assertWalksAt(t, pool, engine, key, at, stepPlace(position))
	if after := startCounts(t, pool, key); !reflect.DeepEqual(after, starts) {
		t.Fatalf("the starts after the completion = %v, before %v; want no start", after, starts)
	}
	row := roleRowOf(t, pool, engine, key, claim.RoleReviewer)
	if row.HandoffRecord != report.HandoffRecord || row.HandoffCommit != report.Commit || row.Verdict != report.Verdict ||
		!reflect.DeepEqual(row.Decision, before.Decision) || !reflect.DeepEqual(recordedPR(t, pool, key).Approval, approval) {
		t.Fatalf("review row after the completion = %+v, want the report but no change to the decision or approval", row)
	}
	var writes []record.StepRecord
	for _, write := range stepWrites(t, pool, key) {
		if write.Report != nil && *write.Report == report.HandoffRecord {
			writes = append(writes, write)
		}
	}
	if len(writes) != 1 || writes[0].ID != run.Kept.ID {
		t.Fatalf("the review report wrote %+v, want one write for the ended run %s", writes, run.Kept.ID)
	}
}

func TestAFirstReportAfterItsRunsEventIsTakenOnTheEndedStep(t *testing.T) {
	t.Parallel()
	t.Run("the default join ended at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		report := defaultWithEndedReview(t, pool, 5, "pass")
		assertFirstReportTaken(t, pool, engine, report, phase.Accepting, 5)
	})

	t.Run("the default join ended back at implementation", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		report := defaultWithEndedReview(t, pool, 2, "fail")
		assertFirstReportTaken(t, pool, engine, report, phase.Implementing, 2)
	})

	t.Run("the owner's serial review ended at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsAt(t, pool, root.Key, root.Generation, 3, nil, "implementer", "reviewer", "acceptance:owner")
		report := seedEndedReview(t, pool, root, stepPlace(2).StepPlace("a"), "pass")
		assertFirstReportTaken(t, pool, engine, report, phase.Accepting, 3)
	})

	t.Run("control: a held task's completion is refused and moves nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := ownerAtReviewing(t, pool, engine)
		report := reviewCompletion(t, pool, root.Key, "head", "pass")
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		before := reportedOf(t, pool, engine, root.Key, claim.RoleReviewer, true)
		result := complete(t, pool, engine, "after-stop", report)
		// The core keeps no stopped state and reads the stopped task as held (workflowcore's
		// line.go), a phase no role works, so the completion is refused for the phase.
		if result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
			t.Fatalf("the reviewer's completion of a held task = %+v, want HANDOFF_NOT_CURRENT_PHASE", result.Refusal)
		}
		if after := reportedOf(t, pool, engine, root.Key, claim.RoleReviewer, true); !reflect.DeepEqual(after.issue, before.issue) || !reflect.DeepEqual(after.task, before.task) {
			t.Fatalf("the refused completion moved %s: before %+v, after %+v", root.Key, before, after)
		}
	})

	t.Run("control: a duplicate of a taken completion is refused and attaches no second report", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		report := defaultWithEndedReview(t, pool, 5, "pass")
		assertFirstReportTaken(t, pool, engine, report, phase.Accepting, 5)
		reports := reportsAt(t, pool, report.Issue, 4)
		dup := complete(t, pool, engine, "duplicate", report)
		if dup.Refusal == nil || dup.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
			t.Fatalf("the duplicate of the reviewer's taken completion = %+v, want HANDOFF_NOT_CURRENT_PHASE", dup.Refusal)
		}
		assertWalksAt(t, pool, engine, report.Issue, phase.Accepting, stepPlace(5))
		if got := reportsAt(t, pool, report.Issue, 4); !reflect.DeepEqual(got, reports) {
			t.Fatalf("the reports of the review step after the duplicate = %v, before %v; want no second report", got, reports)
		}
	})
}
