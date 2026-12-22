package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// nodeTask is the task of a plan node: id, its steps as the plan writes them, the ids of the
// tasks it needs, [] for none, and no attesters, not recorded, the attesters of every task of a run
// of legacy mode, whose completions attest nothing (migratedPool).
func nodeTask(id string, steps []string, needs ...string) record.PlanRecordTask {
	if needs == nil {
		needs = []string{}
	}
	return record.PlanRecordTask{ID: id, Steps: steps, Needs: &needs}
}

// seededNode is the plan node of the run of key at generation on version of the owner's plan that
// seedTasks and laterVersion write ("plan-artifact"), holding tasks.
func seededNode(key string, generation uint64, version int, tasks ...record.PlanRecordTask) record.PlanRecord {
	return record.PlanRecord{ID: PlanID(key, generation), Generation: generation, Source: record.PlanSourceOwner,
		PlanDocument: &record.PlanDocument{ArtifactID: "plan-artifact", Version: version}, Tasks: tasks}
}

// The plan node of a run of several tasks holds each task of the plan, in task id order, with its
// steps and the tasks it needs: Dispatch refuses a need that names a task its node does not hold,
// and the daemon takes that refusal as final for the node's row. At the gate's opening of a plan
// of two tasks, b needing a, the one node written holds a and b, b needing a. A later version taken
// after the work started, which adds c needing b, writes the node again, whole, holding a, b and c.
// At the gate's opening of the plan of tasks a to e, which starts a and b, the one node holds each
// of the five with its needs. The node a hand-over's carry writes (WritePlan) of a run of two tasks
// holds both.
//
// The fault it catches is a node that names one task of a plan of several, so a need of another
// task names a task the node does not hold (its control: planNode filling in the first walk alone,
// `for i, w := range walks[:1]`, under which each node holds a alone and empty tasks after it).
func TestThePlanNodeHoldsEachTask(t *testing.T) {
	t.Parallel()
	t.Run("two tasks, b needing a, and a later version", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})

		firstStep(t, pool, engine, root.Key)

		first := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{first}) {
			t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want the one node holding a and b, b needing a: %+v", root.Key, got, first)
		}

		mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			block("a", ""), block("b", "", "a"), keyed(t, "c", "", []string{"implementer:c", "tester:c"}, "b"))))

		second := seededNode(root.Key, root.Generation, 2, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"),
			nodeTask("c", []string{"implementer:c", "tester:c"}, "b"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{first, second}) {
			t.Fatalf("the plan nodes of %s after version 2 = %+v, want the first and then %+v, whole", root.Key, got, second)
		}
	})

	t.Run("the plan of tasks a to e", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedRolesAToE(t, pool, root)

		firstStep(t, pool, engine, root.Key)

		want := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"tester:b"}),
			nodeTask("c", []string{"reviewer:c"}, "b"), nodeTask("d", []string{"tester:d"}, "a", "c"), nodeTask("e", []string{"implementer:e"}, "d"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{want}) {
			t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want the one node holding a to e with their needs: %+v", root.Key, got, want)
		}
	})

	// A hand-over's carry re-admits an orphan at a new generation in the phase it ran in, so its
	// run never leaves admitted and its node is written at the carry (WritePlan).
	t.Run("a carried run of two tasks", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})

		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.WritePlan(ctx, tx, issue)
		})

		want := seededNode(root.Key, root.Generation, 1, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"))
		if got := planWrites(t, pool, root.Key); !reflect.DeepEqual(got, []record.PlanRecord{want}) {
			t.Fatalf("the plan nodes of the carried %s = %+v, want the one node holding a and b, b needing a: %+v", root.Key, got, want)
		}
	})
}

// A task the owner removes and recreates under the same slug starts over: its join attempt starts
// below the old incarnation's, it inherits none of the old verdicts, its new verdict is stored under
// its new block, and its first run's step record is none of the old incarnation's runs'. That holds
// whether the daemon took the version that removed it or only the later version that recreated it
// (plan.Task.Replaces). A task Legion refuses to remove, a running or a done one, is never freed:
// when the owner restores its block after the refused removal, Dispatch dates the block from the
// restore, and the daemon takes the restored version with the task, its block ID, its attempt and
// its pass unchanged (plan.CompareTasks), and keeps them at a later version once the task is stopped.
// A text edit of the attested task before any of this keeps its block, its pass and its attempt.
//
// The step records differ because a place's count of starts only rises, across every generation
// and every incarnation of its task (record's StartRun), and StepID hashes that count. Its control:
// record's DeleteTasks also deleting the removed tasks' step_starts rows, under which the recreated
// task's first run takes the old first run's record id.
func TestRegisteringARecreatedTaskStartsItsAttestationAttemptOver(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]recreation{
		"removed in a version the daemon took":                     {state: record.TaskStopped, removedFirst: true},
		"recreated in the next version the daemon took":            {state: record.TaskStopped},
		"restored after a refused removal while it runs":           {state: record.TaskRunning, removedFirst: true, refusalCode: "PLAN_REFUSED"},
		"restored after a refused removal once done":               {state: record.TaskDone, removedFirst: true, refusalCode: "TASK_DONE"},
		"restored while it runs, then stopped and another changed": {state: record.TaskRunning, removedFirst: true, stoppedAfter: true, refusalCode: "PLAN_REFUSED"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recreateTask(t, c)
		})
	}
}

// recreation is one case of TestRegisteringARecreatedTaskStartsItsAttestationAttemptOver: the state
// the attesting task c stands in when the owner removes it, whether the daemon is given the version
// that removes it before the version that adds its block back, and whether c, kept on its held
// block, is then stopped before a later version that changes only another task: the block Dispatch
// dates from the restore began at or before the version Legion then holds, so c stays the task
// Legion holds though it is now removable.
type recreation struct {
	state        record.TaskState
	removedFirst bool
	stoppedAfter bool
	refusalCode  string
}

func recreateTask(t *testing.T, c recreation) {
	t.Helper()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	// Task e reviews a and d, so every version attests both whether c stands or not: a version that
	// leaves a task's work unattested is refused (plan.UnattestedSince).
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting},
		planTask{id: "e", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "d"}, state: record.TaskWaiting})
	a, tester, d, e := block("a", ""), block("c", "", "a"), block("d", "", "a", "c"), block("e", "", "a", "d")
	tester.Steps, e.Steps = []plan.Step{{Role: "tester"}}, []plan.Step{{Role: "reviewer"}}
	a.BlockID, tester.BlockID, d.BlockID, e.BlockID = root.Key+"/plan-md#a@1", root.Key+"/plan-md#c@1", root.Key+"/plan-md#d@1", root.Key+"/plan-md#e@1"
	records := record.NewStore()
	evidence := record.Attestation{Issue: root.Key, Generation: root.Generation, Task: "a", Attester: "c", Position: 1,
		Entry: 1, SourceHead: "source", ReadHead: "joined", Verdict: "pass"}
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if _, err := tx.Exec(ctx, `update plan_tasks set block_id = $1 || '/plan-md#' || task || '@1' where issue = $1`, issue.Key); err != nil {
			return err
		}
		for range 3 {
			var err error
			evidence.Attempt, err = records.WaitForJoin(ctx, tx, issue.Key, issue.Generation, "c", engine.now())
			if err != nil {
				return err
			}
		}
		return records.PutAttestation(ctx, tx, evidence)
	})
	token := claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))
	var oldRuns []taskRun
	switch c.state {
	case record.TaskStopped:
		stopTasks(t, pool, root.Key, root.Generation, "c")
		execSQL(t, pool, `update step_starts set run = 'ended' where issue = $1 and task = 'c' and run = 'open'`, root.Key)
		for range 2 {
			seedRun(t, pool, root.Key, root.Generation, "c", 1, token, false)
		}
		oldRuns = taskRunsOf(t, pool, root.Key, "c")
	case record.TaskDone:
		execSQL(t, pool, `update plan_tasks set state = 'done' where issue = $1 and task = 'c'`, root.Key)
	}
	apply := applyFacts(t, pool, engine)
	give := func(version int, tasks ...plan.Task) intake.Result {
		t.Helper()
		return apply(planID(root.Key, root.Generation, version), laterVersion(t, root.Key, root.Generation, version, tasks...))
	}
	stored := func() record.PlanTask {
		t.Helper()
		task, ok := tasksOf(t, pool, engine, root.Key)["c"]
		if !ok {
			t.Fatalf("the plan of %s holds no task c", root.Key)
		}
		return task
	}
	held := func(why string) record.PlanTask {
		t.Helper()
		task := stored()
		if task.BlockID != tester.BlockID || task.JoinAttempt != evidence.Attempt {
			t.Fatalf("%s: task c = %+v, want block %s at attempt %d", why, task, tester.BlockID, evidence.Attempt)
		}
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			kept, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
			if err != nil || len(kept) != 1 || kept[0].Verdict != "pass" || kept[0].Attempt != evidence.Attempt ||
				kept[0].TaskBlockID != a.BlockID || kept[0].AttesterBlockID != tester.BlockID {
				t.Fatalf("%s: the evidence = %+v (%v), want the pass on a by c at attempt %d under %s and %s",
					why, kept, err, evidence.Attempt, a.BlockID, tester.BlockID)
			}
			return nil
		})
		return task
	}
	a.Text = "The attested task with changed instructions."
	if c.state != record.TaskDone {
		tester.Text = "The same task with changed instructions."
	}
	mustTake(t, "the text edit", give(2, a, tester, d, e))
	task := held("after the text edit")
	mayRemove := task.CanRemoveFromPlan()
	if want := c.refusalCode == ""; mayRemove != want {
		t.Fatalf("a later version may remove task c in state %s = %t, want %t", task.State, mayRemove, want)
	}
	if c.removedFirst {
		d.Needs = []string{"a"}
		removal := give(3, a, d, e)
		if mayRemove {
			mustTake(t, "the removal", removal)
			if _, ok := tasksOf(t, pool, engine, root.Key)["c"]; ok {
				t.Fatalf("the removal left task c")
			}
		} else if removal.Refusal == nil || removal.Refusal.Code != c.refusalCode {
			t.Fatalf("the removal of the %s task c = %+v (refusal %+v), want %s", task.State, removal, removal.Refusal, c.refusalCode)
		}
		d.Needs = []string{"a", "c"}
	}
	restored := tester
	restored.BlockID = root.Key + "/plan-md#c@4"
	mustTake(t, "the version that adds c's block back", give(4, a, restored, d, e))
	if !mayRemove {
		if task := held("after the restore"); task.State != c.state {
			t.Fatalf("the restore moved task c to %s, want it %s", task.State, c.state)
		}
		if c.stoppedAfter {
			stopTasks(t, pool, root.Key, root.Generation, "c")
			a.Text = "The attested task, changed once more."
			mustTake(t, "a later version that changes only task a", give(5, a, restored, d, e))
			if task := held("after the stop and a later version"); task.State != record.TaskStopped {
				t.Fatalf("the later version moved task c to %s, want it stopped", task.State)
			}
		}
		return
	}
	recreated := stored()
	if recreated.BlockID != restored.BlockID || recreated.JoinAttempt >= evidence.Attempt || evidence.Attempt != 3 {
		t.Fatalf("recreated task c = %+v, old attempt %d; want block %s and the counter started over", recreated, evidence.Attempt, restored.BlockID)
	}
	seedRun(t, pool, root.Key, root.Generation, "c", 1, token, false)
	runs := taskRunsOf(t, pool, root.Key, "c")
	fresh := slices.IndexFunc(runs, func(run taskRun) bool { return run.block == restored.BlockID })
	if len(oldRuns) < 2 || fresh < 0 || slices.ContainsFunc(oldRuns, func(old taskRun) bool { return old.id == runs[fresh].id }) {
		t.Fatalf("the step records of c went from %+v to %+v; want the recreated task's first run under %s with an id no earlier run of c holds",
			oldRuns, runs, restored.BlockID)
	}
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		before, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil || len(before) != 0 {
			t.Fatalf("the new task inherited evidence: %+v (%v)", before, err)
		}
		evidence.Attempt, evidence.Verdict = recreated.JoinAttempt, "fail"
		if err := records.PutAttestation(ctx, tx, evidence); err != nil {
			return err
		}
		current, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil || len(current) != 1 || current[0].AttesterBlockID != restored.BlockID ||
			current[0].Verdict != "fail" || current[0].SourceHead != evidence.SourceHead {
			t.Fatalf("the new task's verdict was not stored at the same source head: %+v (%v)", current, err)
		}
		return nil
	})
}

// The daemon's default plan gives its one task, default, a block ID of its own (defaultRows). An
// owner's version that keeps the task default, here with new text while it runs, keeps that ID, so
// the pass given on it stays its own, and so does a later version, whose run of `default` Dispatch
// dates from the owner's first version. Its control: givenRows writing the owner's block ID over a
// default plan's, under which the pass reads as another task's.
func TestAnOwnersPlanKeepsTheDefaultTasksBlock(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedDefaultPlan(t, pool, root.Key, root.Generation)
	own := "default:" + PlanID(root.Key, root.Generation)
	execSQL(t, pool, `update plan_tasks set block_id = $2, state = 'running', running_kind = 'step', position = 2
		where issue = $1 and task = 'default'`, root.Key, own)
	standAsRows(t, pool, root.Key)
	records := record.NewStore()
	evidence := record.Attestation{Issue: root.Key, Generation: root.Generation, Task: "default", Attester: "default", Position: 3,
		Entry: 1, SourceHead: "source", ReadHead: "joined", Verdict: "pass"}
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return records.PutAttestation(ctx, tx, evidence)
	})
	apply := applyFacts(t, pool, engine)
	owned := plan.Task{ID: "default", BlockID: root.Key + "/plan-md#default@1"}
	for version, text := range []string{"Build the widget.", "Build the widget, and test it."} {
		owned.Text = text
		mustTake(t, "the owner's version", apply(planID(root.Key, root.Generation, version+1), laterVersion(t, root.Key, root.Generation, version+1, owned)))
		if task := tasksOf(t, pool, engine, root.Key)["default"]; task.BlockID != own {
			t.Fatalf("version %d left task default on block %q, want the daemon's %s", version+1, task.BlockID, own)
		}
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			kept, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
			if err != nil || len(kept) != 1 || kept[0].Verdict != "pass" || kept[0].TaskBlockID != own || kept[0].AttesterBlockID != own {
				t.Fatalf("version %d left the evidence %+v (%v), want the pass on default under %s", version+1, kept, err, own)
			}
			return nil
		})
	}
}

// taskRun is one run of a task as step_starts keeps it: the id of the record its start kept and the
// block of the task it started on.
type taskRun struct{ id, block string }

// taskRunsOf is every run of task on key, in the order of their starts.
func taskRunsOf(t *testing.T, pool *pgxpool.Pool, key, task string) []taskRun {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select record->>'id', block_id from step_starts where issue = $1 and task = $2 order by starts`, key, task)
	if err != nil {
		t.Fatalf("read the runs of %s of %s: %v", task, key, err)
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRun, error) {
		var run taskRun
		return run, row.Scan(&run.id, &run.block)
	})
	if err != nil {
		t.Fatalf("read the runs of %s of %s: %v", task, key, err)
	}
	return runs
}
