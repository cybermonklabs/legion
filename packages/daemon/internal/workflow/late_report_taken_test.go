package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func reviewApprovedNow(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
		if err != nil {
			return err
		}
		reviewer, err := engine.phaseRow(ctx, tx, *issue, claim.RoleReviewer)
		if err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, *issue)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, reviewer, pr, "")
	})

}

func defaultAtJoin(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedJoinedDefaultPlan(t, pool, root.Key, root.Generation)
	firstStep(t, pool, engine, root.Key)
	if task := taskOf(t, pool, engine, root.Key); task.Task != defaultTask {
		t.Fatalf("the first step of %s with no owner's plan stored task %q, want the default rows", root.Key, task.Task)
	}
	move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
	if !issueOf(t, pool, engine, root.Key).RunsAt(phase.Testing, claim.RoleReviewer) {
		t.Fatalf("%s at the join runs no reviewer's step", root.Key)
	}
	return root, reviewer
}

func ownerAtReviewing(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "acceptance:owner")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	return root, reviewer
}

func startCounts(t *testing.T, pool *pgxpool.Pool, key string) map[claim.Role]int {
	t.Helper()
	counts := map[claim.Role]int{}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		counts[role] = len(roleStartsOf(t, pool, key, role))
	}
	return counts
}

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

func assertFirstReportTaken(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, reviewer claim.Token,
	at phase.Phase, place record.TaskPlace, task string, reviewed int) {
	t.Helper()
	starts := startCounts(t, pool, key)
	result := complete(t, pool, engine, "first-report", reportOf(claim.RoleReviewer, reviewer, "review-1"))
	if result.Refusal != nil {
		t.Fatalf("the reviewer's first completion after its review event ended its step = %d %s %q; want it taken, moving nothing, "+
			"with its report on the ended review step", result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
	}
	assertWalksAt(t, pool, engine, key, at, place)
	if after := startCounts(t, pool, key); !reflect.DeepEqual(after, starts) {
		t.Fatalf("the starts after the completion = %v, before %v; want no start: the completion moves nothing", after, starts)
	}
	if row := roleRowOf(t, pool, engine, key, claim.RoleReviewer); row.HandoffRecord != "review-1" {
		t.Fatalf("the reviewer's row = %+v, want its completion's handoff review-1 recorded on it", row)
	}
	if got := reportsAt(t, pool, key, reviewed); len(got) != 1 || got[0] != task+":review-1" {
		t.Fatalf("the reports of the ended review step %d = %v, want one, %s:review-1", reviewed, got, task)
	}
}

func TestAFirstReportAfterItsRunsEventIsTakenOnTheEndedStep(t *testing.T) {
	t.Parallel()
	t.Run("a: no owner's plan, the approval before the reviewer's first completion", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root, reviewer := defaultAtJoin(t, pool, engine)
		reviewApprovedNow(t, pool, engine, root.Key)
		accepting := record.TaskPlace{Kind: record.PlaceStep, Position: 5}
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, accepting)
		assertFirstReportTaken(t, pool, engine, root.Key, reviewer, phase.Accepting, accepting, defaultTask, 4)
	})

	t.Run("b: no owner's plan, the changes request before the reviewer's first completion", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root, reviewer := defaultAtJoin(t, pool, engine)
		reviewRequestsChanges(t, pool, engine, root.Key)
		implementing := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, implementing)
		assertFirstReportTaken(t, pool, engine, root.Key, reviewer, phase.Implementing, implementing, defaultTask, 4)
	})

	t.Run("c: the plan implementer reviewer acceptance:owner, the approval before the reviewer's first completion", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root, reviewer := ownerAtReviewing(t, pool, engine)
		reviewApprovedNow(t, pool, engine, root.Key)
		accepting := record.TaskPlace{Kind: record.PlaceStep, Position: 3}
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, accepting)
		assertFirstReportTaken(t, pool, engine, root.Key, reviewer, phase.Accepting, accepting, "a", 2)
	})

	t.Run("control: a held task's completion is refused and moves nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root, reviewer := ownerAtReviewing(t, pool, engine)
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		before := reportedOf(t, pool, engine, root.Key, claim.RoleReviewer, true)
		result := complete(t, pool, engine, "after-stop", reportOf(claim.RoleReviewer, reviewer, "review-1"))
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
		root, reviewer := defaultAtJoin(t, pool, engine)
		if result := complete(t, pool, engine, "first", reportOf(claim.RoleReviewer, reviewer, "review-1")); result.Refusal != nil {
			t.Fatalf("the reviewer's completion at the join = %+v, want it taken", result.Refusal)
		}
		reviewApprovedNow(t, pool, engine, root.Key)
		accepting := record.TaskPlace{Kind: record.PlaceStep, Position: 5}
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, accepting)
		reports := reportsAt(t, pool, root.Key, 4)
		dup := complete(t, pool, engine, "duplicate", reportOf(claim.RoleReviewer, reviewer, "review-1"))
		if dup.Refusal == nil || dup.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
			t.Fatalf("the duplicate of the reviewer's taken completion = %+v, want HANDOFF_NOT_CURRENT_PHASE", dup.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, accepting)
		if got := reportsAt(t, pool, root.Key, 4); !reflect.DeepEqual(got, reports) {
			t.Fatalf("the reports of the review step after the duplicate = %v, before %v; want no second report", got, reports)
		}
	})
}

func TestARetainedReviewHandoffWaitsForTheApprovalThatMovesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, reviewer := ownerAtReviewing(t, pool, engine)
	before := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
	report := reportOf(claim.RoleReviewer, reviewer, "review-first")
	mustTake(t, "the reviewer's handoff", complete(t, pool, engine, "review-first", report))
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
	if row.HandoffRecord != report.HandoffRecord || row.HandoffVersion != report.HandoffVersion ||
		row.HandoffCommit != report.Commit || !reflect.DeepEqual(row.Decision, before.Decision) {
		t.Fatalf("the retained handoff changed the review verdict or lost the report: before %+v, after %+v, report %+v", before, row, report)
	}
	reviewApprovedNow(t, pool, engine, root.Key)
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))
	row = roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
	if row.HandoffRecord != report.HandoffRecord || row.HandoffCommit != report.Commit {
		t.Fatalf("approval lost the retained handoff: %+v, want report %q at %q", row, report.HandoffRecord, report.Commit)
	}
}
