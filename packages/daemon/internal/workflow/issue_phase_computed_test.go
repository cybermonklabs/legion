package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// leaveStale writes a stale stored copy of key with sql, a statement over key ($1) and args, as no
// writer of the daemon writes one: the copy a release before this one, or a write this release no
// longer makes, could leave. It fails t unless the statement changed key's row.
func leaveStale(t *testing.T, pool *pgxpool.Pool, sql, key string, args ...any) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), sql, append([]any{key}, args...)...)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("leave the stale copy of %s (%s): %v, %d rows changed", key, sql, err, tag.RowsAffected())
	}
}

// standingFromRows is where the engine reads key standing, its phase and its hold, in a
// transaction that writes nothing: the one function of where an issue stands (derivedStanding)
// over the plan rows of its generation as they are now and the issue's own states, on the scope of
// the task that stands where the issue stands (standingScope, tasksStanding). It is the read the
// one writer of the copy writes from (putScope) and the return out of awaiting_children reads.
func standingFromRows(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (phase.Phase, *record.Hold) {
	t.Helper()
	var at phase.Phase
	var hold *record.Hold
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		issue, err := engine.store.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		s, err := engine.standingScope(t.Context(), tx, *issue)
		if err != nil {
			return err
		}
		at, hold, _, err = engine.tasksStanding(t.Context(), tx, s)
		return err
	}); err != nil {
		t.Fatalf("read where %s stands: %v", key, err)
	}
	return at, hold
}

// writtenOver writes key as the store holds it, stale copy and all, through the aggregate write
// of the workflow and of admission (Engine.WriteIssue), which gives no phase, as a fact applies it
// (factTx), and answers the record after it: the copy Dispatch's status and the state route read.
func writtenOver(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) record.Issue {
	t.Helper()
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		return engine.WriteIssue(ctx, tx, *issue)
	})
	return storedIssue(t, pool, key)
}

// sameHold says whether a and b are one hold, from one phase for one reason, whenever it began;
// two nils are one.
func sameHold(a, b *record.Hold) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.From == b.From && a.Reason == b.Reason
}

// assertStandsFromRows fails t unless the engine reads key at want, held by wantHold (nil for no
// hold), where its rows put it (standingFromRows), and unless the next write of key (writtenOver)
// leaves the copy there too, over the stale copy it found.
func assertStandsFromRows(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, want phase.Phase, wantHold *record.Hold) {
	t.Helper()
	if at, hold := standingFromRows(t, pool, engine, key); at != want || !sameHold(hold, wantHold) {
		t.Fatalf("the engine reads %s at %s, hold %+v; want %s, hold %+v, where its rows put it", key, at, hold, want, wantHold)
	}
	if written := writtenOver(t, pool, engine, key); written.Phase != want || !sameHold(written.Hold, wantHold) {
		t.Fatalf("the next write of %s leaves its copy at %s, hold %+v; want %s, hold %+v, where its rows put it",
			key, written.Phase, written.Hold, want, wantHold)
	}
}

// planNow is the plan of key's run at the generation the record holds now, nil for none.
func planNow(t *testing.T, pool *pgxpool.Pool, key string) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		stored, err = records.Plan(t.Context(), tx, key, issue.Generation)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", key, err)
	}
	return stored
}

// soleTask is the one task of key's plan now (planNow), which fails t where the plan holds no
// task or several.
func soleTask(t *testing.T, pool *pgxpool.Pool, key string) record.PlanTask {
	t.Helper()
	stored := planNow(t, pool, key)
	if stored == nil || len(stored.Tasks) != 1 {
		t.Fatalf("the plan of %s = %+v, want one task", key, stored)
	}
	return stored.Tasks[0]
}

// servedIssue is key as the state route serves it (projection.Project), in a transaction that
// writes nothing, with no claim live.
func servedIssue(t *testing.T, pool *pgxpool.Pool, key string) api.Issue {
	t.Helper()
	var state api.State
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		state, err = projection.Project(t.Context(), projection.Inputs{Tx: tx, Store: record.NewStore(), Project: "LEGION", Now: stepClock})
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	issue, served := state.Issues[key]
	if !served {
		t.Fatalf("the state serves no %s", key)
	}
	return issue
}

// openRunEntry is the entry the start of role's open run of key raised (record.Run.Entry), 0 where
// role works no open run of key.
func openRunEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) int64 {
	t.Helper()
	var entry int64
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().OpenRuns(t.Context(), tx, []string{key})
		if run, works := recordtest.RunOfRole(runs, key, role); works {
			entry = run.Entry.Entry
		}
		return err
	}); err != nil {
		t.Fatalf("read the open runs of %s: %v", key, err)
	}
	return entry
}

// openChildrenJudged is the key of each open Dispatch child key waits on as the admission pass
// judges it (record.ReadLineFacts over the project's live issues: LineFacts.StartedParentWaits),
// the judgement the pass moves a started parent into awaiting_children by and takes it back by;
// none where key waits on no open child.
func openChildrenJudged(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var open []string
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issues, err := records.LiveIssues(t.Context(), tx, "LEGION")
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(t.Context(), tx, records, "LEGION", issues, nil)
		for _, child := range facts.StartedParentWaits[key].Open {
			open = append(open, child.Key)
		}
		return err
	}); err != nil {
		t.Fatalf("read the line facts: %v", err)
	}
	return open
}

// Where an issue stands is computed from its step runs and plan rows and its own states (R20),
// never read from the copy the one writer keeps for Dispatch (issues.phase, held_from,
// hold_reason, observed_step_role) nor from a role's phases row, and whether a parent waits on
// open children is judged from Dispatch's open children. Each case moves an issue through the
// engine, then leaves a stale stored copy of one value, and reads that value as production reads
// it: the value from the rows and from Dispatch's open children wins.
//
//   - The phase: the implementer's completion moves the issue to testing; a copy left at
//     implementing is read at testing by the engine, and the next write writes testing over it.
//   - The hold: the tester's failed claim holds the issue and its architect escalates the hold; a
//     copy held from implementing for no reason is read as the hold from testing, escalated.
//   - The observed step role: the implementer's completion moves the plan `implementer checker` to
//     the checker's step; a column naming the implementer is served as the checker, the role of
//     the step's open run.
//   - A step's entry: the tester's step is entered twice; a tester's phases row left at the first
//     entry is served as the entry the open run's start raised, the second (`phaseEntry`).
//   - Whether the issue waits on open children: a parent's open child holds its start of testing,
//     the child closes and the parent comes back; its wait written back as it stood is judged as
//     a wait on no open child, since Dispatch shows the child done.
//   - Merging over done tasks: the merge stands the issue in verifying, its task done at its merge
//     and its own state verifying; a copy left at merging is read at verifying.
//   - A generation with no plan rows and no own state stands at admitted whatever issues.phase
//     holds: a copy at implementing is read at admitted, and the next write writes admitted over
//     it.
func TestTheIssuesPhaseIsComputedFromItsStepRuns(t *testing.T) {
	t.Parallel()
	t.Run("the phase", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		root := stepRoot(t, pool, phase.Implementing)
		seedAt(t, pool, root, phase.Implementing)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

		leaveStale(t, pool, `update issues set phase = 'implementing' where key = $1`, root.Key)

		assertStandsFromRows(t, pool, engine, root.Key, phase.Testing, nil)
	})
	t.Run("the hold", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		root := stepRoot(t, pool, phase.Testing)
		seedAt(t, pool, root, phase.Testing)
		apply := applyFacts(t, pool, engine)
		for _, fact := range []struct {
			id   string
			fact intake.Fact
		}{
			{"tester-failed", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleTester}},
			{"escalated", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision}},
		} {
			if result := apply(fact.id, fact.fact); result.Refusal != nil {
				t.Fatalf("%s of %s was refused: %+v", fact.id, root.Key, result.Refusal)
			}
		}
		if task := soleTask(t, pool, root.Key); task.State != record.TaskHeld || task.HoldReason != record.HoldEscalated {
			t.Fatalf("the task of %s after the escalation = %+v, want it held, escalated", root.Key, task)
		}

		leaveStale(t, pool, `update issues set held_from = 'implementing', hold_reason = null where key = $1`, root.Key)

		assertStandsFromRows(t, pool, engine, root.Key, phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldEscalated})
	})
	t.Run("the observed step role", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), withDeployment(stepEngine(nil))
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
		execSQL(t, pool, `update plan_steps set type = 'testing' where issue = $1 and task = 'a' and role = 'checker'`, root.Key)
		seedAt(t, pool, root, phase.Implementing)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

		leaveStale(t, pool, `update issues set observed_step_role = 'implementer' where key = $1`, root.Key)

		if got := servedIssue(t, pool, root.Key).StepRole; got != "checker" {
			t.Fatalf("the state serves %s at the step role %q, want checker, the role of its step's open run", root.Key, got)
		}
	})
	t.Run("a step's entry", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		root := stepRoot(t, pool, phase.Implementing)
		seedAt(t, pool, root, phase.Implementing)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		first := openRunEntry(t, pool, root.Key, claim.RoleTester)
		move(t, pool, engine, root.Key, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		second := openRunEntry(t, pool, root.Key, claim.RoleTester)
		if first == 0 || second <= first {
			t.Fatalf("the tester's open runs of %s carried the entries %d and then %d, want a second entry above a first", root.Key, first, second)
		}

		leaveStale(t, pool, `update phases set entry = $2 where issue = $1 and role = 'tester'`, root.Key, first)

		if got := servedIssue(t, pool, root.Key).PhaseEntry; got != second {
			t.Fatalf("the state serves %s at the phase entry %d, want %d, the entry its tester's open run raised", root.Key, got, second)
		}
	})
	t.Run("whether it waits on open children", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		root := stepRoot(t, pool, phase.Implementing)
		seedAt(t, pool, root, phase.Implementing)
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		wait := storedIssue(t, pool, root.Key).ChildrenWait
		if wait == nil || wait.Start != phase.Testing || !slices.Equal(wait.Children, []string{cwChild}) {
			t.Fatalf("%s after the implementer's completion waits %+v, want the start of testing held by %s", root.Key, wait, cwChild)
		}
		if open := openChildrenJudged(t, pool, root.Key); !slices.Equal(open, []string{cwChild}) {
			t.Fatalf("the pass judges %s waiting on the open children %v, want %s, which Dispatch shows at todo", root.Key, open, cwChild)
		}
		returnsFromChildren(t, pool, engine, root.Key)
		if back := storedIssue(t, pool, root.Key); back.ChildrenWait != nil {
			t.Fatalf("%s after its return still waits %+v, want no wait", root.Key, back.ChildrenWait)
		}

		leaveStale(t, pool, `update issues set phase = 'awaiting_children', children_wait_start = $2, children_wait_task = $3,
			children_wait_reason = $4, children_wait_since = $5, children_wait_children = $6, children_wait_owner = $7 where key = $1`,
			root.Key, string(wait.Start), wait.Task, wait.Reason, wait.Since, wait.Children, wait.Owner.String())

		if open := openChildrenJudged(t, pool, root.Key); len(open) != 0 {
			t.Fatalf("the pass judges %s waiting on the open children %v, want none: Dispatch shows %s done", root.Key, open, cwChild)
		}
	})
	t.Run("merging over done tasks with issue_state verifying", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		rig, engine := seedMergedRoot(t), stepEngine(nil)
		task, merged := soleTask(t, rig.pool, key), storedIssue(t, rig.pool, key)
		if task.State != record.TaskDone || merged.OwnState != record.IssueVerifying {
			t.Fatalf("%s after its merge = task %+v, own state %q; want its task done and its own state verifying", key, task, merged.OwnState)
		}

		leaveStale(t, rig.pool, `update issues set phase = 'merging' where key = $1`, key)

		assertStandsFromRows(t, rig.pool, engine, key, phase.Verifying, nil)
	})
	t.Run("a generation with no plan rows and no issue_state", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		root := stepRoot(t, pool, phase.Admitted)
		seedAt(t, pool, root, phase.Admitted)
		if stored := planNow(t, pool, root.Key); stored != nil {
			t.Fatalf("%s at admitted holds the plan %+v, want none", root.Key, stored)
		}

		leaveStale(t, pool, `update issues set phase = 'implementing', issue_state = '' where key = $1`, root.Key)

		assertStandsFromRows(t, pool, engine, root.Key, phase.Admitted, nil)
	})
}

// The read of an issue serves a step role exactly where the one function of where an issue stands
// puts it at step, held from step or not (derivedStanding, whose answer standAsRows writes as the
// copy of the phase): the read computes that gate from the plan rows (record's standsAtStepSQL,
// the SQL statement of that function's step half), and each standing below of tasks a and b, each
// on the steps `implementer checker` (a on `planner checker` where it plans), holds the two to one
// answer. Two tasks of one rank are taken in the order the plan's read gives them (record's Plan),
// the database's order of their ids: the ids fix-ui and fixture sort fixture first in the en_US
// order the test databases and CI's sort text in, and fix-ui first in byte order. The owner of the
// wait on open children, whose start the wait holds (record.Issue.WaitHolds), counts as no task:
// running alone it stands the issue in awaiting_children, and beside b at its checker's step the
// issue stands where b stands. A task at its retro or its merge ranks after b's step, as the
// function ranks it. Where a needs b, b was done before a started and has since returned to its
// checker's step. Otherwise z, waiting on a and b, is the plan's only task no other task needs.
// A hold of no phase the record knows stands the issue held from no phase, at no step. The
// table permits that hold only at no act. The fault it catches is a gate that ranks the tasks
// otherwise than issuePhaseOfTasks, breaks a
// tie of rank in another order than the plan's read, that reads a held or stopped task while another
// task runs, a hold for the children as a hold from step, or the owner of the wait on open children
// as a task that stands where its row puts it (each its own case's control: the case reads checker
// where the function puts the issue at another phase, or none where it puts the issue at step).
func TestTheStepRoleAnIssueReadsStandsWhereItsTasksPutIt(t *testing.T) {
	t.Parallel()
	checker, implementer := stepPlace(2), stepPlace(1)
	type taskOf func(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID) error
	hold := func(reason record.HoldReason) taskOf {
		return func(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID) error {
			return records.HoldTask(ctx, tx, task, reason)
		}
	}
	stop := func(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID) error {
		return records.StopTask(ctx, tx, task, "the owner stopped it")
	}
	// originUnknown holds a, at no act, from no phase the record knows, as the step-run upgrade
	// writes the hold of an issue the release before held with no phase (plan_tasks.hold_origin_unknown,
	// store migration 20261207052831_step_runs): no write of this release sets that origin.
	originUnknown := func(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID) error {
		tag, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_origin_unknown = true
			where issue = $1 and generation = $2 and task = $3`, task.Issue(), int64(task.Generation()), task.String())
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("hold task %s of %s from no phase: %d rows changed", task, task.Issue(), tag.RowsAffected())
		}
		return err
	}
	for _, tc := range []struct {
		name string
		// ids are the ids of tasks a and b, "a" and "b" where it is empty.
		ids    [2]string
		aSteps []string
		a      record.TaskPlace
		// needs are the tasks a needs: b, where a is the plan's one task no task needs, the one that
		// merges (record.StoredPlan.MergingTask), whose line alone holds a retro and a merge.
		needs []string
		// b is b's place, where b runs; b waits at no act where it is none.
		b record.TaskPlace
		// bReturns is whether b, done at its place before a started, returns to it once a stands where
		// it is seeded, as a defect found in b's work sends it back: a starts only once its needs are
		// done.
		bReturns bool
		// then writes a once both stand where they are seeded, nil for none.
		then taskOf
		at   phase.Phase
		want claim.Role
		// waits is a's start that the issue's wait on its open children holds, a being the wait's
		// owner; none where the issue waits on no children.
		waits phase.Phase
		// hold is the hold the issue stands under, where the case names one.
		hold *record.Hold
	}{
		{name: "a at its checker's step ahead of b implementing", a: checker, b: implementer, at: phase.Step, want: "checker"},
		{name: "b at its checker's step behind a implementing", a: implementer, b: checker, at: phase.Implementing},
		{name: "b at its checker's step behind a planning", aSteps: []string{"planner", "checker"}, a: implementer, b: checker, at: phase.Planning},
		{name: "fix-ui at its checker's step beside fixture implementing", ids: [2]string{"fix-ui", "fixture"}, a: checker, b: implementer,
			at: phase.Implementing},
		{name: "fixture at its checker's step beside fix-ui implementing", ids: [2]string{"fix-ui", "fixture"}, a: implementer, b: checker,
			at: phase.Step, want: "checker"},
		{name: "a held from its checker's step", a: checker, then: hold(""), at: phase.Held, want: "checker"},
		{name: "a held for the children at its checker's step", a: checker, then: hold(record.HoldForChildren), at: phase.Held},
		{name: "a stopped at its checker's step while b implements", a: checker, b: implementer, then: stop, at: phase.Implementing},
		{name: "a stopped at its checker's step", a: checker, then: stop, at: phase.Held, want: "checker"},
		{name: "a, the owner of the children wait, at its checker's step running alone", a: checker, waits: phase.Step, at: phase.AwaitingChildren},
		{name: "a, the owner of the children wait, implementing beside b at its checker's step", a: implementer, b: checker, waits: phase.Implementing,
			at: phase.Step, want: "checker"},
		{name: "a at its retro beside b at its checker's step", a: record.TaskPlace{Kind: record.PlaceRetro}, needs: []string{"b"}, b: checker,
			bReturns: true, at: phase.Step, want: "checker"},
		{name: "a at its merge beside b at its checker's step", a: record.TaskPlace{Kind: record.PlaceMerge}, needs: []string{"b"}, b: checker,
			bReturns: true, at: phase.Step, want: "checker"},
		{name: "a held at no act from no phase the record knows", then: originUnknown, at: phase.Held, hold: &record.Hold{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), stepEngine(nil)
			ids := tc.ids
			if ids == [2]string{} {
				ids = [2]string{"a", "b"}
			} else {
				var bytesFirst, databaseFirst bool
				if err := pool.QueryRow(t.Context(), `select $1::text < $2::text collate "C", $1::text < $2::text`, ids[0], ids[1]).
					Scan(&bytesFirst, &databaseFirst); err != nil {
					t.Fatalf("read the order of %s and %s: %v", ids[0], ids[1], err)
				}
				if bytesFirst == databaseFirst {
					t.Fatalf("UNKNOWN: the test database sorts %s and %s as byte order does, so this case cannot tell the two orders apart", ids[0], ids[1])
				}
			}
			root := stepRoot(t, pool, phase.Admitted)
			aSteps := tc.aSteps
			if aSteps == nil {
				aSteps = []string{"implementer", "checker"}
			}
			a := planTask{id: ids[0], steps: aSteps, agents: []claim.Agent{claim.Agent(aSteps[0] + "-a"), "checker-a"}, needs: tc.needs,
				state: record.TaskRunning, place: tc.a}
			if tc.a == (record.TaskPlace{}) {
				// No write of this release runs a task at no act; a case with no place for a seeds
				// the row an older release left there (then).
				a.state = record.TaskWaiting
			}
			b := planTask{id: ids[1], steps: []string{"implementer", "checker"}, agents: []claim.Agent{"implementer-b", "checker-b"}, state: record.TaskWaiting}
			if tc.b.Kind != "" {
				b.state, b.place = record.TaskRunning, tc.b
			}
			if tc.bReturns {
				b.state = record.TaskDone
			}
			planned := []planTask{b, a}
			if len(tc.needs) == 0 {
				planned = []planTask{a, b, {id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"},
					needs: []string{ids[0], ids[1]}, state: record.TaskWaiting}}
			}
			seedTasks(t, pool, root.Key, root.Generation, planned...)
			if tc.bReturns {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, b.id), tc.b, record.TaskRunning)
				})
				b.state = record.TaskRunning
			}
			for _, task := range []planTask{a, b} {
				// The open run of a running task's step. A retro's or a merge's run names no role the
				// read serves (record's stepRoleSQL), and the boot pass before the read opens it
				// (bootBefore).
				if task.state == record.TaskRunning && task.place.Kind == record.PlaceStep {
					seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: task.place.Position},
						agentClaim(t, root.Key, task.agents[task.place.Position-1]), record.RunEntry{}, stepClock, true)
				}
			}
			if tc.then != nil {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return tc.then(t.Context(), tx, records, storedTaskID(t, tx, records, root.Key, root.Generation, a.id))
				})
			}
			if tc.waits != "" {
				// The wait holds a's start, as the owner migration leaves a plan of several tasks
				// (cwOwnedWait).
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					issue, err := records.Issue(t.Context(), tx, root.Key)
					if err != nil || issue == nil {
						return fmt.Errorf("read %s before its wait: %v (recorded %t)", root.Key, err, issue != nil)
					}
					issue.SetChildrenWait(&record.ChildrenWait{Owner: storedTaskID(t, tx, records, root.Key, root.Generation, a.id), Start: tc.waits,
						Task: cwOwnedTask, Reason: cwOwnedReason, Since: cwAt, Children: []string{cwChild}})
					return records.PutStanding(t.Context(), tx, *issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
				})
			}
			standAsRows(t, pool, root.Key)

			issue := issueOf(t, pool, engine, root.Key)
			if issue.Phase != tc.at {
				t.Fatalf("UNKNOWN: %s stands in %s, want %s: the case's premise", root.Key, issue.Phase, tc.at)
			}
			if wait := issue.ChildrenWait; tc.waits != "" && (wait == nil || wait.Owner.String() != a.id || wait.Start != tc.waits) {
				t.Fatalf("UNKNOWN: %s holds the wait %+v, want one of task %s holding its start of %s: the case's premise", root.Key, wait, a.id, tc.waits)
			}
			if tc.hold != nil && !sameHold(issue.Hold, tc.hold) {
				t.Fatalf("UNKNOWN: %s stands under the hold %+v, want %+v: the case's premise", root.Key, issue.Hold, tc.hold)
			}
			if issue.ObservedStepRole != tc.want || (issue.ObservedStepRole != "") != (record.StandsAt(issue) == phase.Step) {
				t.Fatalf("%s standing in %s (hold %+v) reads the step role %q, want %q", root.Key, issue.Phase, issue.Hold, issue.ObservedStepRole, tc.want)
			}
		})
	}
}
