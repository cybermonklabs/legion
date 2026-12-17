package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// legacyHeldRoot writes key as the release before the step runs leaves it, in that release's
// columns: a root of its own at generation 1, held, with heldFrom the phase its hold came from, nil
// for a hold of no phase, with no plan rows and no run, and its tree's lifecycle open. The step
// runs' fill (step_runs_unplanned) gives such an issue its plan of one task, default, held at no
// act.
func legacyHeldRoot(t *testing.T, pool *pgxpool.Pool, key string, heldFrom any) {
	t.Helper()
	legacyRoot(t, pool, key, phase.Held, heldFrom, "in_progress")
}

// legacyRoot records a generation-one root in the release-before columns and opens its lifecycle.
func legacyRoot(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, heldFrom any, status string) {
	t.Helper()
	execSQL(t, pool, `insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values ($1, $1, 'LEGION', $1, $2, $3, 1, $4, 'U', 1, 'sjawhar/legion', 'main',
		'sjawhar/legion')`, key, string(at), heldFrom, status)
	seedTreeLifecycle(t, pool, key)
}

// legacyHoldRules are the two slot rules that tell held from admitted, each the daemon's own with
// one of the two phases taken off its list: under heldKeeps an issue standing at held keeps its
// slot and one standing at admitted none, and under admittedKeeps the other way round.
func legacyHoldRules() (heldKeeps, admittedKeeps record.SlotRule) {
	without := func(name string, gone phase.Phase) record.SlotRule {
		rule := record.MainRule
		rule.Name = name
		rule.KeepsSlotIn = slices.DeleteFunc(slices.Clone(record.MainRule.KeepsSlotIn), func(kept phase.Phase) bool { return kept == gone })
		return rule
	}
	return without("held keeps a slot, admitted none", phase.Admitted), without("admitted keeps a slot, held none", phase.Held)
}

// assertLegacyHold fails t unless key, as the record reads it now, stands held with the hold want
// names (its From and its Reason), at stands where every reader of where it stands reads it
// (record.StandsAt), and keeps its slot under heldKeeps exactly where it stands at held and under
// admittedKeeps exactly where it stands at admitted (legacyHoldRules); and unless its one task
// stands at no act in state, with the origin of its hold unknown where unknown says.
func assertLegacyHold(t *testing.T, pool *pgxpool.Pool, key string, want record.Hold, stands phase.Phase, state record.TaskState, unknown bool) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	if issue.Phase != phase.Held || !sameHold(issue.Hold, &want) {
		t.Fatalf("%s stands in %s with hold %+v, want held from %q for %q", key, issue.Phase, issue.Hold, want.From, want.Reason)
	}
	if got := record.StandsAt(issue); got != stands {
		t.Fatalf("%s stands at %s, want %s", key, got, stands)
	}
	heldKeeps, admittedKeeps := legacyHoldRules()
	if got := heldKeeps.KeepsSlot(issue); got != (stands == phase.Held) {
		t.Fatalf("under %q %s standing at %s keeps its slot: %t, want %t", heldKeeps.Name, key, stands, got, stands == phase.Held)
	}
	if got := admittedKeeps.KeepsSlot(issue); got != (stands == phase.Admitted) {
		t.Fatalf("under %q %s standing at %s keeps its slot: %t, want %t", admittedKeeps.Name, key, stands, got, stands == phase.Admitted)
	}
	if task := soleTask(t, pool, key); task.State != state || task.Place != (record.TaskPlace{}) || task.HoldOriginUnknown != unknown {
		t.Fatalf("the task of %s is %s at %+v, its hold's origin unknown %t; want %s at no act, unknown %t",
			key, task.State, task.Place, task.HoldOriginUnknown, state, unknown)
	}
}

// legacyTaskAt is the one task of the plan of key at generation, which fails t where that plan
// holds no task or several.
func legacyTaskAt(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.PlanTask {
	t.Helper()
	var task record.PlanTask
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, key, generation)
		if err != nil {
			return err
		}
		if stored == nil || len(stored.Tasks) != 1 {
			return fmt.Errorf("the plan of %s at generation %d is %+v, want one task", key, generation, stored)
		}
		task = stored.Tasks[0]
		return nil
	})
	return task
}

// An issue the release before held with no phase for its hold (held_from null) stood at held
// itself, and the rule of held decided its slot. The step-run upgrade keeps that: its plan of one
// task stands held at no act with the origin of its hold unknown (plan_tasks.hold_origin_unknown),
// and the first reconciling write (Engine.WriteIssue) derives held from no phase, so it stands at
// held, never at admitted, the phase its task's place at no act derives. Under a rule where held
// keeps a slot and admitted none it keeps its slot, and under the rule the other way round it keeps
// none. The issue held from admitted, whose task stands at the same no act, keeps its known origin
// and stands at admitted under both rules, so no act is no unknown origin. The state route serves
// no heldFrom for the hold of no known origin and admitted for the other. Admission's
// TestAPromotionPreservesAHeldRootsUnknownOriginWithoutStartingAStep covers the promotion and its
// held notice on this task datum. The owner's escalation and its stop of the task keep the unknown
// origin, each with its reason on the issue's copy, read back. The way back keeps the copies, each
// null held_from with it, and the plan of the hold from admitted, and gives each hold of no phase
// back the record the release before held of it, a hold with no plan rows, which that release's
// writer takes as given. The roll forward, with no write of the release before between, writes
// their plans of one task again from the copies, held where the copy names no reason and stopped
// where it names task-stopped, and knows the origin unknown again, of the held task and of the
// stopped one, which stand as they stood.
//
// The fault it catches is an unknown origin read as the admitted of no act (its control:
// record.TaskStanding's `from = ""` read as `from = phase.Admitted`,
// under which that issue stands held from admitted, at admitted, and keeps no slot under the rule
// where held keeps one).
func TestALegacyHoldOfNoKnownOriginKeepsTheHeldRuleThroughTheStepRunUpgrade(t *testing.T) {
	t.Parallel()
	st, pool, pending := storeBeforeTheStepRuns(t)
	const unknown, admitted, stopped = "LEGION-321", "LEGION-322", "LEGION-323"
	keys := []string{unknown, admitted, stopped}
	legacyHeldRoot(t, pool, unknown, nil)
	legacyHeldRoot(t, pool, admitted, string(phase.Admitted))
	legacyHeldRoot(t, pool, stopped, nil)
	if applied, err := st.Migrate(t.Context()); err != nil || applied != pending {
		t.Fatalf("the deploy's migrate over the release before = %d migrations, %v; want the %d from the step runs on", applied, err, pending)
	}

	engine := stepEngine(nil)
	for _, key := range keys {
		writtenOver(t, pool, engine, key)
	}
	assertLegacyHold(t, pool, unknown, record.Hold{}, phase.Held, record.TaskHeld, true)
	assertLegacyHold(t, pool, admitted, record.Hold{From: phase.Admitted}, phase.Admitted, record.TaskHeld, false)
	if served := servedIssue(t, pool, unknown); served.Phase != phase.Held || served.HeldFrom != "" {
		t.Fatalf("the state serves %s in %s held from %q, want held with no heldFrom", unknown, served.Phase, served.HeldFrom)
	}
	if served := servedIssue(t, pool, admitted); served.Phase != phase.Held || served.HeldFrom != string(phase.Admitted) {
		t.Fatalf("the state serves %s in %s held from %q, want held from admitted", admitted, served.Phase, served.HeldFrom)
	}

	apply := applyFacts(t, pool, engine)
	if result := apply("escalate-"+stopped, intake.RetryOrEscalate{Issue: stopped, Decision: intake.EscalateDecision,
		Reason: "a person must look"}); result.Refusal != nil {
		t.Fatalf("the escalation of %s was refused: %+v", stopped, result.Refusal)
	}
	assertLegacyHold(t, pool, stopped, record.Hold{Reason: record.HoldEscalated}, phase.Held, record.TaskHeld, true)
	if result := apply("stop-"+stopped, intake.TaskStopped{Issue: stopped, Task: defaultTask,
		By: claim.Token(treeRoleToken(t, stopped, claim.RoleArchitect)), Generation: 1}); result.Refusal != nil {
		t.Fatalf("the owner's stop of %s was refused: %+v", stopped, result.Refusal)
	}
	assertLegacyHold(t, pool, stopped, record.Hold{Reason: record.HoldTaskStopped}, phase.Held, record.TaskStopped, true)

<<<<<<< ours
	// A rollback runs the ways back newest first: the generation bounds', which puts back the step
	// runs' check on step_starts, the legacy reviewer runs', which deletes its version row alone,
	// then those of the owner of a wait on open children and of the waits on step runs, which go back
	// before the step runs do, then the step runs'.
	wayBacks := []int{generationBoundsMigration, legacyReviewerRunsMigration, childrenWaitOwnerMigration, stepRunWaitsMigration, stepRunsMigration}
||||||| base
	// A rollback runs the ways back newest first: the legacy reviewer runs', which deletes its
	// version row alone, then those of the owner of a wait on open children and of the waits on step
	// runs, which go back before the step runs do, then the step runs'.
	wayBacks := []int{legacyReviewerRunsMigration, childrenWaitOwnerMigration, stepRunWaitsMigration, stepRunsMigration}
=======
	// A rollback runs the ways back newest first: the release with no idle pod release's, which
	// makes again the tables it dropped that an older way back rewrites (pod_resumes), the legacy
	// reviewer runs', which deletes its version row alone, then those of the owner of a wait on open
	// children and of the waits on step runs, which go back before the step runs do, then the step
	// runs'.
	wayBacks := []int{idleReleaseRemovedMigration, legacyReviewerRunsMigration, childrenWaitOwnerMigration, stepRunWaitsMigration, stepRunsMigration}
>>>>>>> theirs
	for _, version := range wayBacks {
		wayBack, err := migrations.WayBack(version)
		if err != nil {
			t.Fatalf("read the way back of migration %d: %v", version, err)
		}
		execSQL(t, pool, wayBack)
	}
	if got, want := textRows(t, pool, `select concat_ws(' ', key, phase, coalesce(held_from, '-'), coalesce(hold_reason, '-'))
		from issues where key = any($1) order by key`, keys), []string{"LEGION-321 held - -", "LEGION-322 held admitted -",
		"LEGION-323 held - task-stopped"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the copies after the way back = %q, want %q: each hold as it stood, its null held_from with it", got, want)
	}
	if got, want := textRows(t, pool, `select concat_ws(' ', issue, task, state, quote_literal(running_kind), position)
		from plan_tasks where issue = any($1) order by issue`, keys), []string{"LEGION-322 default held '' 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan tasks after the way back = %q, want %q: the plan of the hold from admitted stays, each hold of no phase has none", got, want)
	}
	if got := textRows(t, pool, `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'hold_origin_unknown'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the columns hold_origin_unknown after the way back = %q, want none: the release before names none", got)
	}

	if applied, err := st.Migrate(t.Context()); err != nil || applied != len(wayBacks) {
<<<<<<< ours
		t.Fatalf("the roll forward = %d migrations, %v; want the %d the ways back re-armed: the step runs, the waits on step runs, the owner of a wait on open children, the legacy reviewer runs and the generation bounds again",
||||||| base
		t.Fatalf("the roll forward = %d migrations, %v; want the %d the ways back re-armed: the step runs, the waits on step runs, the owner of a wait on open children and the legacy reviewer runs again",
=======
		t.Fatalf("the roll forward = %d migrations, %v; want the %d the ways back re-armed: the step runs, the waits on step runs, the owner of a wait on open children, the legacy reviewer runs and the release with no idle pod release again",
>>>>>>> theirs
			applied, err, len(wayBacks))
	}
	for _, key := range keys {
		writtenOver(t, pool, engine, key)
	}
	assertLegacyHold(t, pool, unknown, record.Hold{}, phase.Held, record.TaskHeld, true)
	assertLegacyHold(t, pool, admitted, record.Hold{From: phase.Admitted}, phase.Admitted, record.TaskHeld, false)
	assertLegacyHold(t, pool, stopped, record.Hold{Reason: record.HoldTaskStopped}, phase.Held, record.TaskStopped, true)
}

// The unknown origin of a legacy hold lives as long as the hold on its task: a hand-over that
// carries the run copies it to the new generation (record.Store.CarryPlan), and a copy that starts
// the plan from its start holds none; the store's release of the hold (record.Store.ReleaseTask,
// which ReleaseHeldTasks makes) and a move of the task (record.Store.MoveTask) end it with the hold,
// the released task waiting at no act for its first act, where no act ran. The normal ends of a
// held root's hold take a task held at no act the same way, whether its hold's origin is unknown or
// admitted: a person's todo on the root (releaseHeldRoot) and the architect's retry (retryOrEscalate)
// each end the hold into the wait for the task's first act (waitAtNoAct), its hold's reason and
// origin gone, so the issue stands at admitted with no hold, where the design gate, the waiting line
// and admission start its first step; the todo's re-admission waits on the task for that start, and
// no phase is read from the issue's copy into it. The table refuses the one hold the unknown origin
// cannot stand beside, a hold for children, which stands at a retro or a merge
// (plan_tasks_hold_origin_unknown_check).
//
// The fault it catches is a release of a hold at no act that leaves the task running at no act,
// where no role works. Its control replaces ReleaseTask's expression below with 'running', under
// which the released issue's task runs at no act:
//
//	case when running_kind = '' then 'waiting' else 'running' end
func TestTheUnknownOriginOfALegacyHoldLivesAsLongAsItsHold(t *testing.T) {
	t.Parallel()
	st, pool, pending := storeBeforeTheStepRuns(t)
	const released, moved = "LEGION-331", "LEGION-332"
	const todoUnknown, todoAdmitted, retryUnknown, retryAdmitted = "LEGION-333", "LEGION-334", "LEGION-335", "LEGION-336"
	legacyHeldRoot(t, pool, released, nil)
	legacyHeldRoot(t, pool, moved, nil)
	legacyHeldRoot(t, pool, todoUnknown, nil)
	legacyHeldRoot(t, pool, todoAdmitted, string(phase.Admitted))
	legacyHeldRoot(t, pool, retryUnknown, nil)
	legacyHeldRoot(t, pool, retryAdmitted, string(phase.Admitted))
	if applied, err := st.Migrate(t.Context()); err != nil || applied != pending {
		t.Fatalf("the deploy's migrate over the release before = %d migrations, %v; want the %d from the step runs on", applied, err, pending)
	}
	records := record.NewStore()
	engine := stepEngine(nil)
	for _, key := range []string{released, moved, todoUnknown, todoAdmitted, retryUnknown, retryAdmitted} {
		writtenOver(t, pool, engine, key)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.CarryPlan(t.Context(), tx, released, 1, 2, true); err != nil {
			return err
		}
		return records.CarryPlan(t.Context(), tx, released, 1, 3, false)
	})
	if task := legacyTaskAt(t, pool, released, 2); task.State != record.TaskHeld || task.Place != (record.TaskPlace{}) || !task.HoldOriginUnknown {
		t.Fatalf("the task of %s carried with its run is %s at %+v, its hold's origin unknown %t; want held at no act, unknown",
			released, task.State, task.Place, task.HoldOriginUnknown)
	}
	if task := legacyTaskAt(t, pool, released, 3); task.State != record.TaskWaiting || task.HoldOriginUnknown {
		t.Fatalf("the task of %s copied from its start is %s, its hold's origin unknown %t; want waiting with no hold", released,
			task.State, task.HoldOriginUnknown)
	}

	err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.HoldTask(ctx, tx, storedTaskID(t, tx, records, released, 1, defaultTask), record.HoldForChildren)
	})
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != "plan_tasks_hold_origin_unknown_check" {
		t.Fatalf("a hold for children of the task of %s, whose hold's origin is unknown = %v, want the check plan_tasks_hold_origin_unknown_check to refuse it (23514)",
			released, err)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.ReleaseTask(t.Context(), tx, storedTaskID(t, tx, records, released, 1, defaultTask)); err != nil {
			return err
		}
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, moved, 1, defaultTask), record.TaskPlace{}, record.TaskWaiting)
	})
	apply := applyFacts(t, pool, engine)
	for _, key := range []string{todoUnknown, todoAdmitted} {
		if result := apply("todo-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: key, Rank: "U"}); result.Refusal != nil {
			t.Fatalf("the person's todo on %s was refused: %+v", key, result.Refusal)
		}
	}
	for _, key := range []string{retryUnknown, retryAdmitted} {
		if result := apply("retry-"+key, intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision}); result.Refusal != nil {
			t.Fatalf("the architect's retry of %s was refused: %+v", key, result.Refusal)
		}
	}
	for _, end := range []struct {
		key         string
		readmission *record.Readmission
	}{
		{released, nil}, {moved, nil},
		{todoUnknown, &record.Readmission{Issue: todoUnknown, Seq: 2}}, {todoAdmitted, &record.Readmission{Issue: todoAdmitted, Seq: 2}},
		{retryUnknown, nil}, {retryAdmitted, nil},
	} {
		task := soleTask(t, pool, end.key)
		if task.State != record.TaskWaiting || task.Place != (record.TaskPlace{}) || task.HoldReason != "" || task.HoldOriginUnknown ||
			!reflect.DeepEqual(task.Readmission, end.readmission) {
			t.Fatalf("the task of %s after the end of its hold is %s at %+v for %q, its hold's origin unknown %t, naming the re-admission %+v; "+
				"want waiting at no act for its first act with no hold, naming %+v", end.key, task.State, task.Place, task.HoldReason,
				task.HoldOriginUnknown, task.Readmission, end.readmission)
		}
		if written := writtenOver(t, pool, engine, end.key); written.Phase != phase.Admitted || written.Hold != nil {
			t.Fatalf("%s after the end of its hold stands in %s with hold %+v, want admitted with none, where its task stands",
				end.key, written.Phase, written.Hold)
		}
	}
}

// stepRunWaitsMigration and childrenWaitOwnerMigration are the versions of the migrations above the
// step runs that a declared wait and an issue's wait on its open children stand on
// (20261208231848_step_run_waits.up.sql, 20261209072212_children_wait_owner.up.sql): a rollback runs
// their ways back, newest first, before the step runs'. idleReleaseRemovedMigration is the newest
// migration (20261214120300_idle_release_removed.up.sql), whose way back makes again the table the
// step run waits' way back rewrites.
const (
	stepRunWaitsMigration       = 20261208231848
	childrenWaitOwnerMigration  = 20261209072212
	idleReleaseRemovedMigration = 20261214120300
)
