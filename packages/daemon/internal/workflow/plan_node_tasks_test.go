package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
			block("a", ""), block("b", "", "a"), block("c", "", "b"))))

		second := seededNode(root.Key, root.Generation, 2, nodeTask("a", []string{"implementer:a"}), nodeTask("b", []string{"implementer:b"}, "a"),
			nodeTask("c", []string{"implementer:c"}, "b"))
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
// (plan.Task.Replaces). A text edit before either keeps the block, the pass and its attempt.
//
// The step records differ because a place's count of starts only rises, across every generation
// and every incarnation of its task (record's StartRun), and StepID hashes that count. Its control:
// record's DeleteTasks also deleting the removed tasks' step_starts rows, under which the recreated
// task's first run takes the old first run's record id.
func TestRegisteringARecreatedTaskStartsItsAttestationAttemptOver(t *testing.T) {
	t.Parallel()
	for name, removedFirst := range map[string]bool{
		"removed in a version the daemon took":          true,
		"recreated in the next version the daemon took": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recreateTask(t, removedFirst)
		})
	}
}

func recreateTask(t *testing.T, removedFirst bool) {
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting})
	a, c, d := block("a", ""), block("c", "", "a"), block("d", "", "a", "c")
	c.Steps = []plan.Step{{Role: "tester"}}
	a.BlockID, c.BlockID, d.BlockID = root.Key+"/plan-md#a@1", root.Key+"/plan-md#c@1", root.Key+"/plan-md#d@1"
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
	tester := claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))
	for range 2 {
		seedRun(t, pool, root.Key, root.Generation, "c", 1, tester, false)
	}
	oldRuns := taskRunsOf(t, pool, root.Key, "c")
	stopTasks(t, pool, root.Key, root.Generation, "c")
	apply := applyFacts(t, pool, engine)
	register := func(version int, tasks ...plan.Task) {
		t.Helper()
		mustTake(t, "register plan", apply(planID(root.Key, root.Generation, version),
			laterVersion(t, root.Key, root.Generation, version, tasks...)))
	}
	c.Text = "The same task with changed instructions."
	register(2, a, c, d)
	read := func(want string, present bool) {
		t.Helper()
		stored, ok := tasksOf(t, pool, engine, root.Key)["c"]
		if ok != present || ok && stored.BlockID != want {
			t.Fatalf("task c = %+v, present %t; want block %q, present %t", stored, ok, want, present)
		}
	}
	read(c.BlockID, true)
	if edited := tasksOf(t, pool, engine, root.Key)["c"]; edited.JoinAttempt != evidence.Attempt {
		t.Fatalf("the edited task's attempt is %d, want %d", edited.JoinAttempt, evidence.Attempt)
	}
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		kept, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil || len(kept) != 1 || kept[0].Verdict != "pass" || kept[0].Attempt != evidence.Attempt || kept[0].AttesterBlockID != c.BlockID {
			t.Fatalf("the edited task's evidence = %+v (%v), want its pass at attempt %d under %s", kept, err, evidence.Attempt, c.BlockID)
		}
		return nil
	})
	if removedFirst {
		d.Needs = []string{"a"}
		register(3, a, d)
		read("", false)
		d.Needs = []string{"a", "c"}
	}
	c.BlockID = root.Key + "/plan-md#c@4"
	register(4, a, c, d)
	read(c.BlockID, true)
	recreated := tasksOf(t, pool, engine, root.Key)["c"]
	if recreated.JoinAttempt >= evidence.Attempt || evidence.Attempt != 3 {
		t.Fatalf("recreated task's attempt %d, old attempt %d; want the counter to start over", recreated.JoinAttempt, evidence.Attempt)
	}
	seedRun(t, pool, root.Key, root.Generation, "c", 1, tester, false)
	runs := taskRunsOf(t, pool, root.Key, "c")
	fresh := slices.IndexFunc(runs, func(run taskRun) bool { return run.block == c.BlockID })
	if len(oldRuns) != 2 || fresh < 0 || slices.ContainsFunc(oldRuns, func(old taskRun) bool { return old.id == runs[fresh].id }) {
		t.Fatalf("the step records of c went from %+v to %+v; want the recreated task's first run under %s with an id no earlier run of c holds",
			oldRuns, runs, c.BlockID)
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
		if err != nil || len(current) != 1 || current[0].AttesterBlockID != c.BlockID ||
			current[0].Verdict != "fail" || current[0].SourceHead != evidence.SourceHead {
			t.Fatalf("the new task's verdict was not stored at the same source head: %+v (%v)", current, err)
		}
		return nil
	})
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
