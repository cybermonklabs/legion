package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
