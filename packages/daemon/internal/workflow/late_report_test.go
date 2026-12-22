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

// reported is what a refused report must leave as it found: the issue, its task where it has plan
// rows, the reporting role's phases row, the number of outbox rows and, of those, the late-report
// notices of the issue, which a refusal of a held task's report queues none of.
type reported struct {
	issue       record.Issue
	task        *record.PlanTask
	row         record.PhaseRow
	outbox      int
	lateReports int
}

func reportedOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, planned bool) reported {
	t.Helper()
	now := reported{issue: issueOf(t, pool, engine, key), row: roleRowOf(t, pool, engine, key, role), outbox: outboxRows(t, pool),
		lateReports: len(noticesOfKind(t, pool, key, lateReportNotice))}
	if planned {
		task := taskOf(t, pool, engine, key)
		now.task = &task
	}
	return now
}

// lateReportNotice is the notice kind of a late report (internal/core/workflow's NoticeLateReport),
// which the refusal of a held task's report does not queue: it tells no one, as the engine's
// refusal told no one.
const lateReportNotice record.NoticeKind = "late-report"

// assertRefusalWrote fails unless the records stand after a refusal as they stood before it: a
// refusal writes nothing, and tells no one.
func assertRefusalWrote(t *testing.T, pool *pgxpool.Pool, engine *Engine, role claim.Role, before reported) {
	t.Helper()
	if after := reportedOf(t, pool, engine, before.issue.Key, role, before.task != nil); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused late report changed %s:\n want %+v\n got  %+v", before.issue.Key, before, after)
	}
}

// assertLateReport fails unless result is the 409 code whose message is want, and the issue, its
// task, the outbox and the role's row stand as before (assertRefusalWrote), whatever handoff record
// it names.
func assertLateReport(t *testing.T, pool *pgxpool.Pool, engine *Engine, role claim.Role, result intake.Result, code, want, _ string, before reported) {
	t.Helper()
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != code || result.Refusal.Message != want {
		t.Fatalf("the late report = %+v, want 409 %s %q", result.Refusal, code, want)
	}
	assertRefusalWrote(t, pool, engine, role, before)
}

// For an issue with plan rows, the first report of a run an event ended is taken: it moves
// nothing, and is recorded on the role's row. Once the owner's stop holds the issue, no report of
// it is taken: the workflow core keeps no stopped state and reads a task the record holds stopped
// as held (workflowcore's line.go), a phase no role works, so each report is refused
// HANDOFF_NOT_CURRENT_PHASE in the core's words, whichever step it is of and however the stop
// ended that step. The refusal moves nothing, writes nothing and tells no one
// (assertRefusalWrote). A report of a task whose issue left the workflow is refused the same code
// for the phase done, and a report of another run HANDOFF_STALE_GENERATION.
func TestALateReportIsTakenAfterAnEventAndRefusedWhileItsTaskIsHeld(t *testing.T) {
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

		if result := complete(t, pool, engine, "late", reportOf(claim.RoleReviewer, reviewer, "review-1")); result.Refusal != nil {
			t.Fatalf("the reviewer's first report after the changes request = %+v, want it taken", result.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, implementing)
		if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.HandoffRecord != "review-1" {
			t.Fatalf("the reviewer's row = %+v, want the taken report recorded on it", row)
		}
	})

	// The owner stops the task at the step a review's request for changes sent it back to, before
	// the reviewer's report of the run that request ended arrives. The stop holds the issue, and
	// the core reads its task as held, so the reviewer's report of the run the request ended is
	// refused with the implementer's: a held phase is a phase no role works, whether the run the
	// report is of ended with the stop or before it.
	t.Run("a review that requested changes, then the owner's stop at the step it went back to", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
		reviewRequestsChanges(t, pool, engine, root.Key)
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		implementer := seedPhaseWorker(t, pool, root.Key, claim.RoleImplementer, "")
		apply := applyFacts(t, pool, engine)
		if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		stopped := &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped, Since: new(stepClock)}
		if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, stopped) {
			t.Fatalf("%s after the stop stands in %s with hold %+v, want held %+v", root.Key, held.Phase, held.Hold, stopped)
		}

		before := reportedOf(t, pool, engine, root.Key, claim.RoleReviewer, true)
		assertLateReport(t, pool, engine, claim.RoleReviewer, complete(t, pool, engine, "late", reportOf(claim.RoleReviewer, reviewer, "review-1")), "HANDOFF_NOT_CURRENT_PHASE",
			"the reviewer does not run phase held of LEGION-208; this completion changed nothing", "review-1", before)

		before = reportedOf(t, pool, engine, root.Key, claim.RoleImplementer, true)
		assertLateReport(t, pool, engine, claim.RoleImplementer, complete(t, pool, engine, "late-implementer", reportOf(claim.RoleImplementer, implementer, "implement-2")), "HANDOFF_NOT_CURRENT_PHASE",
			"the implementer does not run phase held of LEGION-208; this completion changed nothing",
			"implement-2", before)
	})

	t.Run("the owner's stop ended the tester's step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		tester := seedPhaseWorker(t, pool, "LEGION-208", claim.RoleTester, "")
		root := stoppedAtTesting(t, pool, engine)
		const held = "the tester does not run phase held of LEGION-208; this completion changed nothing"

		// A late report that names no handoff record is refused as one that names one: the held
		// phase is read before any record the report carries.
		before := reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
		assertLateReport(t, pool, engine, claim.RoleTester, complete(t, pool, engine, "late-bare", reportOf(claim.RoleTester, tester, "")), "HANDOFF_NOT_CURRENT_PHASE", held, "", before)

		before = reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
		assertLateReport(t, pool, engine, claim.RoleTester, complete(t, pool, engine, "late", reportOf(claim.RoleTester, tester, "test-1")), "HANDOFF_NOT_CURRENT_PHASE", held, "test-1", before)
	})

	t.Run("a failed step with no step to return to held the task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		// The type is forged: no plan of this release writes it. Each failed step of Legion's a plan
		// can hold comes after its implementer (plan.Supported), so only a stored type that no plan
		// gives, or a role of the deployment standing before the implementer, reaches the engine's
		// stop of a return with nowhere to go (returnTarget), which holds the issue.
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
			t.Fatalf("store the implementer step's type as review: %v", err)
		}
		reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
		reviewRequestsChanges(t, pool, engine, root.Key)
		if held := issueOf(t, pool, engine, root.Key); !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Reviewing, Reason: record.HoldTaskStopped, Since: new(stepClock)}) {
			t.Fatalf("%s stands in %s with hold %+v, want held from reviewing for the stopped task since %s", root.Key, held.Phase, held.Hold, stepClock)
		}
		before := reportedOf(t, pool, engine, root.Key, claim.RoleReviewer, true)

		result := complete(t, pool, engine, "late", reportOf(claim.RoleReviewer, reviewer, "review-1"))

		assertLateReport(t, pool, engine, claim.RoleReviewer, result, "HANDOFF_NOT_CURRENT_PHASE",
			"the reviewer does not run phase held of LEGION-208; this completion changed nothing",
			"review-1", before)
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

		stale := reportOf(claim.RoleTester, tester, "test-1")
		stale.Generation = 2
		before := reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
		assertLateReport(t, pool, engine, claim.RoleTester, complete(t, pool, engine, "another-run", stale), "HANDOFF_STALE_GENERATION",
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
		assertLateReport(t, pool, engine, claim.RoleTester, complete(t, pool, engine, "left", reportOf(claim.RoleTester, tester, "test-1")), "HANDOFF_NOT_CURRENT_PHASE",
			"the tester does not run phase done of LEGION-208; this completion changed nothing", "", before)
	})
}

// A task stopped in its retro or in its merge stands at no step of its plan: the retro and the
// merge are the acts of its line after its steps (record.PlaceRetro, record.PlaceMerge). The late
// report of the role that worked it, the implementer's of the retro and the merger's of the merge,
// is refused HANDOFF_NOT_CURRENT_PHASE, as a report of a phase no role works while the issue is
// held, and never TASK_STOPPED, which answers only the report of a step the stop ended
// (the workflow core's report, TASK_STOPPED). Each report is of the phase of the run its role's
// claim last ran at the generation (the core's reportedRun, record.Run.Phase): the merger's of
// merging and the implementer's of its retro, each the phase the hold is from, so each reports the
// run the stop ended, and the core answers it nothing late because neither the merge nor the retro is a step. The
// implementer's completion of implementing is the fact the completion route applies, so its row
// keeps that completion's handoff record as its last one, as a real run leaves it. Each late
// report has the fields the role's `legion` tool sends while the issue is held
// (packages/pi-shared/src/handoff-record.ts, findHandoffReport) and the completion route requires
// (api's handoffComplete: a commit from the implementer and from the merger). The implementer's
// names its newest handoff record, implementing's, at that record's version and with the head
// that record names as its commit. The merger's names no record and no version,
// since merging ends with no record and the route refuses a merge report that names one
// (HANDOFF_RECORD_MISMATCH), and its commit is the one its workspace stands on. Either refusal
// writes nothing: the issue, its task, the role's row and the outbox stand as they were.
func TestALateReportOfTheRetroOrTheMergeAfterAStopIsNotCurrent(t *testing.T) {
	t.Parallel()
	const head = "head"
	for _, tc := range []struct {
		name string
		role claim.Role
		// after takes the task on from the implementer's completion of its step to where the owner
		// stops it, at in place. handoff and version are the record the role's report names, ""
		// and 0 for none.
		after   []TriggerKind
		at      phase.Phase
		place   record.TaskPlace
		handoff string
		version int
	}{
		{name: "the implementer's report of the retro", role: claim.RoleImplementer,
			at: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro}, handoff: "implement-1", version: 1},
		{name: "the merger's report of the merge", role: claim.RoleMerger, after: []TriggerKind{TriggerRetroCompleted},
			at: phase.Merging, place: record.TaskPlace{Kind: record.PlaceMerge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			walksTodaysLine(t, pool, root.Key, root.Generation)
			implementer := seedPhaseWorker(t, pool, root.Key, claim.RoleImplementer, "")
			if result := complete(t, pool, engine, "implemented", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer,
				Summary: "implemented", Commit: head, HandoffRecord: "implement-1", HandoffVersion: 1}); result.Refusal != nil {
				t.Fatalf("the implementer's completion of implementing was refused: %+v", result.Refusal)
			}
			for _, trigger := range tc.after {
				move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
			}
			assertWalksAt(t, pool, engine, root.Key, tc.at, tc.place)
			worker := seedPhaseWorker(t, pool, root.Key, tc.role, "")
			if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
			}
			stopped := &record.Hold{From: tc.at, Reason: record.HoldTaskStopped, Since: new(stepClock)}
			if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, stopped) {
				t.Fatalf("%s after the stop stands in %s with hold %+v, want held %+v", root.Key, held.Phase, held.Hold, stopped)
			}
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.Place != tc.place {
				t.Fatalf("task a after the stop is %s at %+v, want stopped at %+v", task.State, task.Place, tc.place)
			}
			var recorded string
			if err := pool.QueryRow(t.Context(), `select handoff_record from phases where issue = $1 and role = 'implementer' and step_task = 'a' and step_place = 1`,
				root.Key).Scan(&recorded); err != nil || recorded != "implement-1" {
				t.Fatalf("the implementer's row of step 1 after its completion records %q (%v), want implement-1 as its handoff", recorded, err)
			}
			before := reportedOf(t, pool, engine, root.Key, tc.role, true)

			result := complete(t, pool, engine, "late", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: tc.role, Claim: worker, Summary: "the late report",
				Commit: head, HandoffRecord: tc.handoff, HandoffVersion: tc.version})

			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
				t.Fatalf("the %s's late report after the stop at %s = %+v, want 409 HANDOFF_NOT_CURRENT_PHASE", tc.role, tc.at, result.Refusal)
			}
			assertRefusalWrote(t, pool, engine, tc.role, before)
		})
	}
}
