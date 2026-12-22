package workflow

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheDefaultTaskTakesTheIssuesBranchAndQueuesNoJoin(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
		ownersPlan(t, root.Key, root.Generation, 1, keyed(t, "default", "Build the widget.", []string{"implementer", "reviewer"}))))

	firstStep(t, pool, engine, root.Key)

	if task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); task.Branch != "legion/LEGION-208" {
		t.Errorf("the branch of task %s after the first step = %q, want the issue's own, legion/LEGION-208", task.Task, task.Branch)
	}
	const working = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	if implementer := lastStart(t, pool, root.Key, claim.RoleImplementer); !strings.HasPrefix(implementer, working) {
		t.Errorf("the implementer's task at the first step = %q,\nwant it to open with the issue's working copy %q", implementer, working)
	}
	if rows := outboxOf(t, pool, string(record.OutboxKindIssueBranch)); len(rows) != 1 {
		t.Errorf("the issue_branch rows = %+v, want one", rows)
	}
	if rows := outboxOf(t, pool, string(record.OutboxKindTaskBranch)); len(rows) != 0 {
		t.Errorf("the task_branch rows = %+v, want none: the issue_branch row makes the one task's branch", rows)
	}
}

// Each task that starts takes its branch (startTaskCopy): the task default the issue's own, each
// other task its own (#11579, task branches by id). The move to its first step and the start join
// nothing by themselves: whether a first start waits for the join of its needs is the workflow
// core's (coreworkflow.ReadyOp.Join), which its writer writes (joinFirst), so a start the core
// named no join for queues no task_branch row, whatever branch the task holds or whatever it needs.
// Each case writes the plan's rows through the record and starts each task on its scope itself, as
// WriteReadyStart does with no join named, so each task starts where the case puts it. The join
// through the loader and the core is TestEachStartOfATaskWaitsForItsJoin's, and the core's rule
// TestAFirstStartNamesTheJoinOfItsNeeds's.
//
// The faults it catches: a branch given to the wrong task or given again, and an engine that joins
// a task's needs at its move or its start where the core named no join (the rule moveTask held
// before the core named it).
func TestEachTaskThatStartsTakesItsBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// needs is the needs of each task of the plan, by id.
		needs map[string][]string
		// starts is the tasks that start, in order.
		starts []string
		// branches is the branch each task holds after the starts.
		branches map[string]string
	}{
		{
			// Task z, needing a and b and never started, is the plan's one task that no task needs,
			// as intake requires (record.HoldPlanSinks): without it the plan holds its issue, and
			// the workflow core refuses the start of a (Events.Start answers the hold).
			name:     "the second task takes the first give of its slug",
			needs:    map[string][]string{"a": nil, "b": nil, "z": {"a", "b"}},
			starts:   []string{"a", "b"},
			branches: map[string]string{"a": "legion/LEGION-208.a", "b": "legion/LEGION-208.b", "z": ""},
		},
		{
			name:     "default takes the issue's branch even after another task starts",
			needs:    map[string][]string{"a": nil, "default": nil, "z": {"a", "default"}},
			starts:   []string{"a", "default"},
			branches: map[string]string{"a": "legion/LEGION-208.a", "default": "legion/LEGION-208", "z": ""},
		},
		{
			name:     "default takes the issue's branch whatever it needs",
			needs:    map[string][]string{"default": {"b"}, "b": nil},
			starts:   []string{"default"},
			branches: map[string]string{"default": "legion/LEGION-208", "b": ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, Source: record.PlanSourceOwner,
				ArtifactID: planArtifact, GivenAt: engine.now()}
			tasks := map[string]record.PlanTask{}
			var rows []record.PlanTask
			var steps []record.PlanStep
			for _, id := range slices.Sorted(maps.Keys(tc.needs)) {
				tasks[id] = record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: id, PlanVersion: 1,
					BlockText: "Build part " + id + ".", Needs: tc.needs[id], State: record.TaskWaiting}
				rows = append(rows, tasks[id])
				steps = append(steps, record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: id, Position: 1,
					Role: "implementer", Type: "implementation"})
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if err := engine.store.PutPlan(ctx, tx, version, rows, steps); err != nil {
					return err
				}
				for _, task := range tc.starts {
					s, err := engine.scopeOf(ctx, tx, root, task)
					if err != nil {
						return err
					}
					if err := engine.startTaskCopy(ctx, tx, &s); err != nil {
						return err
					}
					if err := engine.moveTask(ctx, tx, &s, phase.Implementing, stepPlace(1), record.TaskRunning); err != nil {
						return err
					}
					if err := engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{StepWaitFrom: phase.Admitted}, readPull(nil)); err != nil {
						return err
					}
				}
				return nil
			})

			// The plan is read in a fact's transaction (factTx), with no boot pass before it, as the
			// starts above left it.
			var stored *record.StoredPlan
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				stored, err = engine.store.Plan(ctx, tx, root.Key, root.Generation)
				return err
			})
			branches := map[string]string{}
			for _, task := range stored.Tasks {
				branches[task.Task] = task.Branch
			}
			if !reflect.DeepEqual(branches, tc.branches) {
				t.Fatalf("the branch of each task = %v, want %v", branches, tc.branches)
			}
			if rows := outboxOf(t, pool, string(record.OutboxKindTaskBranch)); len(rows) != 0 {
				t.Fatalf("the task_branch rows = %+v, want none: the core named no join, so the move and the start join nothing", rows)
			}
		})
	}
}

// The old collision refusal rejects version 2 with either spelling of the incumbent's record.
func TestPlanAddsDefaultBesideALegacyTaskOnTheBareBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, branch string }{
		{name: "assigned", branch: "legion/LEGION-208"},
		{name: "implicit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a"}, state: record.TaskWaiting})
			if tc.branch != "" {
				seedTaskBranch(t, pool, root.Key, "a", tc.branch)
			}
			result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", []string{"tester:a"}),
				keyed(t, "default", "", []string{"implementer:default"}),
				keyed(t, "z", "", []string{"reviewer:z"}, "a", "default")))
			mustTake(t, "version 2 adds default beside a", result)
			stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
			if stored.Version.Version != 2 {
				t.Fatalf("stored version = %d, want 2", stored.Version.Version)
			}
			task, ok := stored.TaskOf("default")
			if !ok {
				t.Fatal("the plan does not hold default")
			}
			if got := stored.PredictedTaskBranch(root.Key, task, nil); got != "legion/LEGION-208.default" {
				t.Errorf("predicted branch for default = %q, want legion/LEGION-208.default", got)
			}
			if tasks := tasksOf(t, pool, engine, root.Key); tasks["a"].Branch != tc.branch {
				t.Errorf("task a's branch changed from %q to %q", tc.branch, tasks["a"].Branch)
			}
		})
	}
}

// The old refusal rejects the readmitted rows. Giving default the bare ref before the earlier
// task starts also breaks the case where default starts first; the non-readmitted row is a control.
func TestPlanAddsDefaultBesideAReadmittedTaskOnTheBareBranch(t *testing.T) {
	t.Parallel()
	const bare = "legion/LEGION-208"
	for _, tc := range []struct {
		name         string
		readmitted   bool
		defaultFirst bool
		// unwritten leaves a's row with no branch, as a release before written task branches did.
		unwritten bool
	}{
		{name: "legacy first", readmitted: true},
		{name: "default first", readmitted: true, defaultFirst: true},
		{name: "unwritten legacy branch, default first", readmitted: true, unwritten: true, defaultFirst: true},
		{name: "not readmitted", defaultFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRootAt(t, pool, "LEGION-208", phase.Admitted, 2)
			legacy := planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)}
			seedTasks(t, pool, root.Key, 1, legacy)
			if !tc.unwritten {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					branch, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, 1, "a"))
					if err == nil && branch != bare {
						t.Fatalf("the earlier task took branch %q, want %q", branch, bare)
					}
					return err
				})
			}
			legacy.state, legacy.place = record.TaskWaiting, record.TaskPlace{}
			seedTasks(t, pool, root.Key, root.Generation, legacy)
			if tc.readmitted {
				execSQL(t, pool, `update issues set readmitted_generation = 2, readmitted_seq = 10 where key = $1`, root.Key)
			}
			tasks := []plan.Task{
				keyed(t, "a", "", []string{"tester:a"}),
				keyed(t, "default", "", []string{"implementer:default"}),
				keyed(t, "z", "", []string{"reviewer:z"}, "a", "default"),
			}
			if tc.defaultFirst {
				tasks[0], tasks[1] = tasks[1], tasks[0]
			}
			result := applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, tasks...))
			mustTake(t, "version 2 with a and default", result)
			stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
			if stored == nil || stored.Version.Version != 2 {
				t.Fatalf("registered plan = %+v, want version 2", stored)
			}
			wantDefault, wantA := bare, bare+".a"
			if tc.readmitted {
				wantDefault, wantA = bare+".default", bare
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				readmitted, err := record.ReadmittedTaskBranches(t.Context(), tx, root.Key, root.Generation)
				if err != nil {
					return err
				}
				task, ok := stored.TaskOf("default")
				if !ok {
					t.Fatal("the plan does not hold default")
				}
				if got := stored.PredictedTaskBranch(root.Key, task, readmitted); got != wantDefault {
					t.Errorf("predicted branch for default = %q, want %s", got, wantDefault)
				}
				records := record.NewStore()
				for _, task := range tasks[:2] {
					want := wantA
					if task.ID == "default" {
						want = wantDefault
					}
					branch, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task.ID))
					if err != nil || branch != want {
						t.Fatalf("assign %s: got %q, %v; want %q", task.ID, branch, err, want)
					}
				}
				return nil
			})
		})
	}
}
