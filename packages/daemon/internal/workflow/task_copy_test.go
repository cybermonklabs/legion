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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// An owner's plan of one task starts with no branch of its own: at its first step the one task
// holds the issue's own branch, legion/<KEY>, which the issue_branch row makes, its step is told
// the working copy of the issue, and no task_branch row is queued for it. Each of the three is its
// own assertion, so a start that gave the task a branch of its own fails all three.
func TestTheOneTaskOfAPlanTakesTheIssuesBranchAndQueuesNoRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
		ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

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

// Each task that starts takes its branch (startTaskCopy), and each that does not hold the issue's
// own branch, or that needs other tasks, waits for its join (moveTask) and queues one task_branch
// row that names it (start): the row makes its branch on GitHub, at the work of its needs.
// Each case writes the plan's rows through the record and starts each task on its scope itself, as
// startReady does, so each task starts where the case puts it, and a task starts only after each of
// its needs is done (record.Store.StartTask). The third case's task holds the issue's branch and
// needs another, which a later version reaches (see the case).
func TestASecondTaskQueuesItsBranchRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// needs is the needs of each task of the plan, by id.
		needs map[string][]string
		// first is the tasks of a version 1 before the case's version, each started and then stopped
		// by its owner; the case's version is then version 2, after which each waits at no act again
		// with its pass raised, as the engine leaves a stopped task a version changes.
		first []string
		// starts is the tasks that start, in order.
		starts []string
		// done is the tasks moved to done after their start, before the next start.
		done map[string]bool
		// branches is the branch each task holds after the starts.
		branches map[string]string
		// rows is the task each task_branch row names, in the order they were queued.
		rows []string
	}{
		{
			// Task z, needing a and b and never started, is the plan's one task that no task needs,
			// as intake requires (record.HoldPlanSinks): without it the plan holds its issue, and
			// the workflow core refuses the start of a (Events.Start answers the hold).
			name:     "the second task takes the first give of its slug and queues its row",
			needs:    map[string][]string{"a": nil, "b": nil, "z": {"a", "b"}},
			starts:   []string{"a", "b"},
			branches: map[string]string{"a": "legion/LEGION-208", "b": "legion/LEGION-208.b", "z": ""},
			rows:     []string{"b"},
		},
		{
			name:     "a task that needs another queues its row",
			needs:    map[string][]string{"a": nil, "b": {"a"}},
			starts:   []string{"a", "b"},
			done:     map[string]bool{"a": true},
			branches: map[string]string{"a": "legion/LEGION-208", "b": "legion/LEGION-208.b"},
			rows:     []string{"b"},
		},
		{
			// Once plans with needs run, a task starts after the tasks it needs, so the issue's
			// branch, which the generation's first task to start takes, is given already, save to
			// a task that started on it before a later version gave it a need. The case holds
			// record.PlanTask.JoinsNeeds's rule: a task that needs others queues its row whatever
			// branch it holds, so its branch joins the work of its needs.
			name:     "the task that holds the issue's branch and needs another queues its row, for the join",
			needs:    map[string][]string{"a": {"b"}, "b": nil},
			first:    []string{"a"},
			starts:   []string{"b", "a"},
			done:     map[string]bool{"b": true},
			branches: map[string]string{"a": "legion/LEGION-208", "b": "legion/LEGION-208.b"},
			rows:     []string{"b", "a"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, Source: record.PlanSourceOwner,
				ArtifactID: planArtifact, GivenAt: engine.now()}
			stepOf := func(id string) record.PlanStep {
				return record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"}
			}
			var first []record.PlanTask
			var firstSteps []record.PlanStep
			for _, id := range tc.first {
				first = append(first, record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: id, PlanVersion: 1,
					BlockText: "Build part " + id + ".", State: record.TaskStopped, Place: stepPlace(1), StoppedReason: "the owner stopped it"})
				firstSteps = append(firstSteps, stepOf(id))
			}
			if len(first) > 0 {
				version.Version = 2
			}
			var rows []record.PlanTask
			var steps []record.PlanStep
			for _, id := range slices.Sorted(maps.Keys(tc.needs)) {
				rows = append(rows, record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: id, PlanVersion: version.Version,
					BlockText: "Build part " + id + ".", Needs: tc.needs[id], State: record.TaskWaiting})
				steps = append(steps, stepOf(id))
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				if len(first) > 0 {
					earlier := version
					earlier.Version = 1
					if err := recordtest.PutPlan(ctx, tx, engine.store, earlier, first, firstSteps); err != nil {
						return err
					}
				}
				if err := engine.store.PutPlan(ctx, tx, version, rows, steps); err != nil {
					return err
				}
				for _, id := range tc.first {
					if err := engine.store.MoveTask(ctx, tx, storedTaskID(t, tx, engine.store, root.Key, root.Generation, id), record.TaskPlace{}, record.TaskWaiting); err != nil {
						return err
					}
					if err := engine.store.PutReturnCounts(ctx, tx, root.Key, root.Generation, id, record.ReturnCounts{Pass: 1}); err != nil {
						return err
					}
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
					if tc.done[task] {
						if err := engine.store.MoveTask(ctx, tx, storedTaskID(t, tx, engine.store, root.Key, root.Generation, task), stepPlace(1), record.TaskDone); err != nil {
							return err
						}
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
			var named []string
			for _, row := range outboxOf(t, pool, string(record.OutboxKindTaskBranch)) {
				if row.issue != root.Key || row.payload["generation"] != float64(root.Generation) {
					t.Fatalf("a task_branch row = %+v, want one of %s at generation %d", row, root.Key, root.Generation)
				}
				task, _ := row.payload["task"].(string)
				named = append(named, task)
			}
			if !reflect.DeepEqual(named, tc.rows) {
				t.Fatalf("the tasks the task_branch rows name = %v, want %v", named, tc.rows)
			}
		})
	}
}
