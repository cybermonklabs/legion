package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// joinRowsOf is each task_branch row of the outbox of key, oldest first, as `<task> at <generation>`.
func joinRowsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select (payload->>'task') || ' at ' || (payload->>'generation') from outbox
		where kind = 'task_branch' and issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the task_branch rows of %s: %v", key, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the task_branch rows of %s: %v", key, err)
	}
	return named
}

// joinEnds applies the end of task's join on its stored branch, needs, attempt and source heads,
// with no conflict, as the executor of its task_branch row applies it. In attestation mode its
// head is the fixture's task pull request head, or head-<task> before that pull request exists.
// The fact is applied raw (applyFactsRaw), so the end of one join does not end another.
func joinEnds(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var joined intake.TaskJoined
	var id string
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, _ := s.plan.TaskOf(task)
		id = fmt.Sprintf("task-joined:%s:%d:%s:%d:%v", key, issue.Generation, task, row.JoinAttempt, row.StepWaitSince)
		joined = intake.TaskJoined{Issue: key, Generation: issue.Generation, Task: task, Branch: row.BranchOf(key),
			Needs: row.Needs, Attempt: row.JoinAttempt, Allocation: row.BranchAllocation}
		if row.BranchAllocation != 0 {
			if _, err := record.KeepTaskRefStart(ctx, tx, row.BranchAllocation, joined.Branch, "head-"+task); err != nil {
				return err
			}
			if err := record.FinishTaskRefStart(ctx, tx, row.BranchAllocation, joined.Branch); err != nil {
				return err
			}
		}
		if s.plan.TaskAttestations {
			inputs, ready := s.plan.JoinInputs(task)
			if !ready {
				t.Fatalf("task %s has no passed input heads for its join", task)
			}
			joined.Head, joined.SourceHeads, joined.Inputs = "head-"+task, inputs, maps.Clone(inputs)
			pr, err := engine.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return err
			}
			if pr != nil {
				joined.Head = pr.HeadSHA
			}
		}
		return nil
	})
	joinFactSpent(t, "the end of the join of task "+task, applyFactsRaw(t, pool, engine)(id, joined))
}

// joinsEnd applies the end of the join of each task of key whose step waits for its join (joinEnds),
// in task id order, skipping any task whose start is held by its issue's wait on open Dispatch
// children (record.StartHeldByChildren), as the outbox applies the end of each join it ran: what a
// test whose act starts tasks on branches of their own reads once those joins ended.
func joinsEnd(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var stored *record.StoredPlan
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = engine.store.Plan(ctx, tx, key, issue.Generation)
		return err
	})
	if stored == nil {
		return
	}
	var waiting []string
	for _, row := range stored.Tasks {
		if row.State != record.TaskRunning || row.StepWait != record.StepWaitJoin {
			continue
		}
		s, ok := scopeOn(issue, stored, row.Task)
		if ok && record.StartHeldByChildren(issue, stored, row.Task, s.walk.placePhase()) {
			continue
		}
		waiting = append(waiting, row.Task)
	}
	slices.Sort(waiting)
	for _, id := range waiting {
		joinEnds(t, pool, engine, key, id)
	}
}

// joinsEndAll is joinsEnd for each issue of the store that holds a running task whose step waits
// for its join, in key order: what a test that applies a fact of any issue reads once the joins the
// fact queued ended (applyFacts).
func joinsEndAll(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select distinct t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
		where t.state = 'running' and t.step_wait = 'join' order by t.issue`)
	if err != nil {
		t.Fatalf("read the issues whose steps wait for their join: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues whose steps wait for their join: %v", err)
	}
	for _, key := range keys {
		joinsEnd(t, pool, engine, key)
	}
}

// roleBlock is the plan_task block of task id as a version gives it: "Do <id>." with text added,
// one step of role whose agent key is id, and needs.
func roleBlock(id, role, text string, needs ...string) plan.Task {
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: []plan.Step{{Role: role, Key: id}}}
}

// Each start of a task joins its needs at the one place that starts a step (Engine.start): the
// first start of a task from waiting or stopped writes that its step waits for its join
// (Engine.joinFirst, record.Store.WaitForJoin) where the workflow core names the join
// (coreworkflow.ReadyOp.Join: its branch is not the issue's own or it needs other tasks), and the
// start queues the task's task_branch row and keeps the wait, so nothing of the step starts until
// the end of the join (intake.TaskJoined) starts it. A task that holds the issue's own branch and
// needs none queues no row, and its step starts at once, as the one task of a plan of one does
// (TestThePlansOneTaskStartsAtOnceOnTheIssuesBranch).
//
// The fault it catches is a first step whose entry is raised before the join of its needs ended
// (its control: a first start with no write of the wait for a join, so d's step starts at once and
// the assertion that it waits fails), and a step that waits for a join where it joins nothing: a
// move back (its control: Engine.moveTask writing the wait on every move into running), or the
// start of the task that holds the issue's branch and needs none (its control: the core's
// startJoins answering true). Under either control that step queues a task_branch row, starts
// nothing and waits, and each of the three assertions of its case fails: the two cases end no join
// after their act (taskMovesRaw, firstStepRaw), and assert the rows and the starts before the wait.
// It also catches the second task of the gate's opening, on a branch of its own and needing none,
// starting with no join (its control: the core's startJoins reading the needs alone, or the loader
// reading every task on the issue's branch, Task.OnIssueBranch): b's start then queues no row and
// raises its entry on a branch no join made.
func TestEachStartOfATaskWaitsForItsJoin(t *testing.T) {
	t.Parallel()
	t.Run("the first start of a task with needs waits for its join", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
		seedTaskBranch(t, pool, root.Key, "c", "legion/"+root.Key+".c")

		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.ready(ctx, tx, issue, coreworkflow.ReadyVersion, "", "", "", "")
		})

		if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"d at 1"}) {
			t.Fatalf("the task_branch rows of %s = %v, want d's one", root.Key, rows)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitJoin)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the implementer's starts of %s = %+v, want none: d's step waits for its join", root.Key, starts)
		}
		assertNothingStarted(t, pool, root.Key, "d", stepPlace(1))

		joinEnds(t, pool, engine, root.Key, "d")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Fatalf("the implementer's starts of %s after d's join = %+v, want d's one", root.Key, starts)
		}
	})
	t.Run("a restart of a task with needs waits at no act, and its first start waits for its join", func(t *testing.T) {
		t.Parallel()
		// z, needing a, c and x and never started, is each version's one task that no task needs,
		// as intake requires (record.HoldPlanSinks).
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"reviewer:a"}, agents: []claim.Agent{"rev-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:c", "tester:c"}, agents: []claim.Agent{"impl-c", "impl-c"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "c", "x"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
		seedTaskBranch(t, pool, root.Key, "c", "legion/"+root.Key+".c")
		stopTasks(t, pool, root.Key, root.Generation, "c")

		mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			roleBlock("a", "reviewer", ""), keyed(t, "c", " Again.", []string{"implementer:c", "tester:c"}, "x"), roleBlock("x", "tester", ""),
			roleBlock("z", "reviewer", "", "a", "c", "x"))))

		if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"c at 1"}) {
			t.Fatalf("the task_branch rows of %s after version 2 = %v, want c's one", root.Key, rows)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitJoin)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the implementer's starts of %s = %+v, want none: c's step waits for its join", root.Key, starts)
		}

		joinEnds(t, pool, engine, root.Key, "c")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitNone)
		run := entryOf(t, pool, root.Key, claim.RoleImplementer)
		c := tasksOf(t, pool, engine, root.Key)["c"]
		if run.Ref.Place() != stepPlace(1).StepPlace("c") || run.Entry.Entry == 0 || run.Entry.MovedBack || c.Counts.Pass != 1 {
			t.Fatalf("the implementer's run after c's join is %+v with c's pass %d, want c's first step with an entry raised as a first start "+
				"and pass 1: a restart whose task needs a task waits at no act, and the workflow core's selection starts it as a waiting task", run, c.Counts.Pass)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Fatalf("the implementer's starts of %s after c's join = %+v, want c's one", root.Key, starts)
		}
	})
	t.Run("a move back to a first step joins nothing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "d", steps: []string{"implementer:d", "reviewer:d"}, agents: []claim.Agent{"impl-d", "rev-d"}, needs: []string{"x"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskDone, place: stepPlace(1)})
		seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")

		taskMovesRaw(t, pool, engine, root.Key, "d", TriggerReviewRejected, "The review requests changes.")

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Errorf("the task_branch rows of %s after d moved back = %v, want none: a move back is no start of the task", root.Key, rows)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Errorf("the implementer's starts of %s after d moved back = %+v, want d's one", root.Key, starts)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
	})
	t.Run("the task that holds the issue's branch and needs none starts at once", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "default", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"default"}, state: record.TaskWaiting})

		firstStepRaw(t, pool, engine, root.Key)

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Errorf("the task_branch rows of %s = %v, want none: default holds the issue's branch and needs nothing", root.Key, rows)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Errorf("the implementer's starts of %s = %+v, want default's one", root.Key, starts)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "default", stepPlace(1), record.StepWaitNone)
	})
	t.Run("the gate's second task, on a branch of its own and needing none, waits for its join", func(t *testing.T) {
		t.Parallel()
		// z, needing default and b and never started, is the plan's one task that no task needs, as
		// intake requires (record.HoldPlanSinks). Only the task default takes the issue's own branch
		// (plan.TaskBranchInPlan, #11579), so default starts on it at once.
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "default", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: []string{"default", "b"}, state: record.TaskWaiting})

		firstStepRaw(t, pool, engine, root.Key)

		if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"b at 1"}) {
			t.Fatalf("the task_branch rows of %s = %v, want b's one: b works on a branch of its own", root.Key, rows)
		}
		tasks := tasksOf(t, pool, engine, root.Key)
		if branch, want := tasks["b"].BranchOf(root.Key), claim.IssueBranch(root.Key)+".b"; branch != want {
			t.Fatalf("task b works on %s, want its own branch %s", branch, want)
		}
		assertWaits(t, tasks, "default", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitJoin)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 || starts[0].PlanTask != "default" {
			t.Fatalf("the implementer's starts of %s = %+v, want default's one: b's step waits for its join", root.Key, starts)
		}

		joinEnds(t, pool, engine, root.Key, "b")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitNone)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 2 {
			t.Fatalf("the implementer's starts of %s after b's join = %+v, want default's and b's", root.Key, starts)
		}
	})
}

// A join that waited at a re-admission starts again: task d, which needs c, runs at its first
// step, which waits for its join, and the task_branch row of its join at generation 1 has not run.
// The re-admission of the issue carries its run to generation 2, d's wait among it, and the row of
// generation 1 will finish without acting (the outbox's taskBranch), so the settle of the
// re-admission's fact queues d's join at generation 2 (the workflow core's joinCarried), and d
// keeps its wait: nothing of its step starts. The end of the join of generation 1 changes nothing;
// the end of the join of generation 2 starts d's step.
//
// The fault it catches is a join that nothing queues again, so its task waits for ever (its
// control: the settle without the core's joinCarried: no row at generation 2, and the test fails).
func TestAJoinThatWaitedAtAReadmissionStartsAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	branch := "legion/" + root.Key + ".d"
	seedTaskBranch(t, pool, root.Key, "d", branch)
	attempt := joinWaits(t, pool, root.Key, root.Generation, "d")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(root.Key, record.TaskBranch{Generation: root.Generation, Task: "d", Attempt: attempt}, stepClock)
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(t.Context(), tx, row)
	})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		next := root
		next.Generation++
		if err := recordtest.WriteIssue(ctx, tx, engine.store, next); err != nil {
			return err
		}
		return engine.store.CarryPlan(ctx, tx, root.Key, root.Generation, next.Generation, true)
	})

	if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"d at 1", "d at 2"}) {
		t.Fatalf("the task_branch rows of %s after its re-admission = %v, want d's at generation 1 and d's at generation 2", root.Key, rows)
	}
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitJoin)
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the implementer's starts of %s = %+v, want none: d's step waits for its join", root.Key, starts)
	}

	apply := applyFactsRaw(t, pool, engine)
	joinFactSpent(t, "the end of d's join at generation 1", apply("task-joined:1",
		intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: branch, Needs: []string{"c"}, Attempt: attempt}))
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitJoin)

	joinFactSpent(t, "the end of d's join at generation 2", apply("task-joined:2",
		intake.TaskJoined{Issue: root.Key, Generation: root.Generation + 1, Task: "d", Branch: branch, Needs: []string{"c"}, Attempt: attempt}))
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts of %s after d's join at generation 2 = %+v, want d's one", root.Key, starts)
	}
}

// The task default of a plan of one starts at its first step at once, on the issue's own branch:
// it needs none and takes that branch at its first start (record.Store.AssignTaskBranch), so the
// start queues no task_branch row and its step waits for no join.
//
// It is the twin of TestEachStartOfATaskWaitsForItsJoin's last case on a plan of one task, and
// ends no join after the start (firstStepRaw), so a step that waited is read waiting.
//
// The fault it catches is the task default waiting for a join (its control: the core's
// startJoins answering true, under which its start queues a task_branch row, starts nothing and
// waits, and the assertions of the rows, the starts and the wait each fail).
func TestDefaultTaskWithoutNeedsStartsAtOnceOnTheIssuesBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "default", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})

	firstStepRaw(t, pool, engine, root.Key)

	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Errorf("the task_branch rows of %s = %v, want none: a holds the issue's own branch and needs nothing", root.Key, rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Errorf("the implementer's starts of %s = %+v, want a's one", root.Key, starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	if branch := tasks["default"].BranchOf(root.Key); branch != claim.IssueBranch(root.Key) {
		t.Errorf("default works on %s, want the issue's own branch %s", branch, claim.IssueBranch(root.Key))
	}
	assertWaits(t, tasks, "default", stepPlace(1), record.StepWaitNone)
}

func TestReAdmittedDefaultStartsWithoutResettingItsBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRootAt(t, pool, "LEGION-208", phase.Admitted, 2)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	spec := planTask{id: "default", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting}
	seedTasks(t, pool, root.Key, 1, spec)
	seedTasks(t, pool, root.Key, root.Generation, spec)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		_, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, 1, "default"))
		return err
	})
	execSQL(t, pool, `update issues set readmitted_generation = 2, readmitted_seq = 10 where key = $1`, root.Key)
	firstStepRaw(t, pool, engine, root.Key)
	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Errorf("task branch rows of re-admitted default = %v, want none", rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Errorf("implementer starts of re-admitted default = %+v, want one", starts)
	}
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "default", stepPlace(1), record.StepWaitNone)
}

// The first join's writer leaves on the issue the caller holds the running steps a fresh read of the
// store gives, as moveTask does for its move: b, which needs a, done, moves to its first step,
// running, on a branch of its own (startTaskCopy, moveTask, putScope), and joinFirst writes that the
// step waits for its join. A step that waits is no running step (record.RunningOf reads none), so
// both read none, and what reads the issue's running steps after the start's join (the merge
// forward's worker of a step, RunWorkerAt) finds no worker of b.
//
// The fault it catches is a writer of the join that leaves the running steps moveTask read before
// it (its control: joinFirst with no read of them again, under which the held issue still names
// b's step running).
func TestTheFirstJoinLeavesTheRunningStepsAFreshReadGives(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", root.Key, err, issue != nil)
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "b")
		if err != nil {
			return err
		}
		if err := engine.startTaskCopy(ctx, tx, &s); err != nil {
			return err
		}
		if err := engine.moveTask(ctx, tx, &s, phase.Implementing, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		if _, err := engine.putScope(ctx, tx, &s); err != nil {
			return err
		}
		if err := engine.joinFirst(ctx, tx, &s); err != nil {
			return err
		}
		read, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		if len(read.Running) != 0 || !slices.Equal(s.issue.Running, read.Running) {
			t.Errorf("after b's first join, the held issue's running steps = %+v and a fresh read's = %+v, want none in both: b's step waits for its join",
				s.issue.Running, read.Running)
		}
		return nil
	})
}
