package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startsSince is every start of key's outbox newer than mark (lastOutboxID), oldest first: the
// starts a write after mark queued. A start written over its task's start that no delivery ran is
// among them, since it is a row of its own (record.Postgres.EnqueueStart), while the starts of its
// role (roleStartsOf) name its agent no more often than before.
func startsSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, request := range supervisesSince(t, pool, key, mark) {
		if request.Op == "start" {
			starts = append(starts, request)
		}
	}
	return starts
}

// seedAToE writes the plan of root, standing at admitted with its admission slot: tasks a to e of
// one step each, each step its own agent's, where c needs b, d needs a and c, and e needs d, so e
// is the task that merges, each waiting. Its first step then starts a and b.
func seedAToE(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"d"}, state: record.TaskWaiting})
}

// keyed is the plan_task block of task id as a version gives it: "Do <id>." with text added, its
// steps as words, `role` or `role:key`, and needs.
func keyed(t *testing.T, id, text string, words []string, needs ...string) plan.Task {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", words, err)
	}
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: steps}
}

// stepWords is the stored steps of task of key's plan at its generation, each `role:key`.
func stepWords(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) []string {
	t.Helper()
	stored := planStandingOf(t, pool, engine, key, issueOf(t, pool, engine, key).Generation).plan
	var words []string
	for _, step := range stored.Steps[task] {
		words = append(words, step.Role+":"+step.AgentKey)
	}
	return words
}

// A later version adds, changes and removes tasks by the state of each. Of tasks a (`implementer
// reviewer`, running at its implementer's step), g (`implementer`, needing a), k (`tester`,
// needing a) and z (`implementer`, needing g and k, the task that merges), each step its own
// agent's, version 2 adds f (`implementer`, needing nothing, which z now needs in place of k),
// changes g's steps to `implementer reviewer` and removes k, neither of which has started: Legion
// takes it, f runs in the same transaction, g waits with its two steps, and k is gone, never
// started. Version 3 gives the running a's step 1 a role of another phase (a tester's in place of
// its implementer's, which plan.RunningChange refuses: the running step keeps its phase) and is
// refused with the one reason that names a, and a keeps the steps it started with: its
// implementation passes, on stepRoot's #42 on
// the issue's branch, which a holds, and its review approved, a is done at step 2, its last. g,
// whose need is done, starts on a branch of its own and runs its changed steps, its implementation,
// on g's own pull request, moving it to its new review under its own reviewer; no tester ever
// starts.
//
// The fault it catches is a version that changes what runs, or that loses a task it adds or
// changes (its control: version 3 changing only the waiting g again, which Legion takes, so the
// assertion of the refusal fails), and a version 3 that register_plan refuses before the engine
// reads it, so the engine judges a plan no owner can give (its control: the version 3 `tester:at
// reviewer:ar`, whose tester has no work to judge, under which plan.Refusals answers a reason).
func TestALaterVersionAddsChangesAndRemovesTasks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"impl-a", "rev-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "g", steps: []string{"implementer:g"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-c"}, needs: []string{"g", "k"}, state: record.TaskWaiting})
	apply := applyFacts(t, pool, engine)
	aBlock := keyed(t, "a", "", []string{"implementer:a", "reviewer:ar"})
	fBlock := keyed(t, "f", "", []string{"implementer:f"})
	gChanged := keyed(t, "g", "", []string{"implementer:g", "reviewer:gr"}, "a")
	zBlock := keyed(t, "z", "", []string{"implementer:z"}, "f", "g")

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, aBlock, fBlock, gChanged, zBlock)))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "f", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "g", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
	if _, ok := tasks["k"]; ok {
		t.Fatalf("the plan of %s holds k after version 2 removed it", root.Key)
	}
	if got := stepWords(t, pool, engine, root.Key, "g"); !slices.Equal(got, []string{"implementer:g", "reviewer:gr"}) {
		t.Fatalf("task g's steps after version 2 = %v, want implementer:g reviewer:gr", got)
	}

	third := laterVersion(t, root.Key, root.Generation, 3,
		keyed(t, "a", "", []string{"tester:at", "implementer:a", "reviewer:ar"}), fBlock, gChanged, zBlock)
	// The route holds each version to plan.Refusals before the engine reads it (api's plan route).
	if refused := plan.Refusals(third.Plan, engine.cfg.Deployment); len(refused) != 0 {
		t.Fatalf("version 3 is a plan register_plan refuses before the engine reads it: %+v", refused)
	}
	result := apply("version-3", third)

	if want := intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")}); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("version 3, which gives the running a's step 1 a role of another phase, = %+v, want refused with the one reason of a, %+v", result.Refusal, want)
	}
	if got := stepWords(t, pool, engine, root.Key, "a"); !slices.Equal(got, []string{"implementer:a", "reviewer:ar"}) {
		t.Fatalf("task a's steps after version 3 was refused = %v, want the steps it started with", got)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertTask(t, tasks, "g", record.TaskRunning, stepPlace(1))
	seedTaskPRs(t, pool, root.Key, "g")
	taskMoves(t, pool, engine, root.Key, "g", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "g", record.TaskRunning, stepPlace(2))
	if _, ok := tasks["k"]; ok {
		t.Fatalf("the plan of %s holds k once a is done", root.Key)
	}
	want := []claim.Token{agentClaim(t, root.Key, "rev-x"), agentClaim(t, root.Key, "reviewer")}
	if got := startClaims(t, pool, root.Key, claim.RoleReviewer); !slices.Equal(got, want) {
		t.Fatalf("the reviewer's starts of %s name the claims %v, want %v: a's review, then g's on its changed steps", root.Key, got, want)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
		t.Fatalf("the tester's starts of %s = %+v, want none: k never started", root.Key, starts)
	}
}

// A version that moves the merge away from a running task is refused: of tasks a, done, and c,
// which needs a and so is the task that merges, running at its implementer's step, a version that
// adds d, which needs c, would make d the task that merges and end c's line at its last step. It is
// refused with the one reason of c, which names d, and writes nothing: the plan holds no d, and a
// and c stand as they stood. The same holds while c is held at its step, which is read as a running
// task. The twin: while a runs and c waits, the same version is taken, and d waits for c.
//
// The fault it catches is a version that gives the merge of a running task to another task (its
// control: compareVersion comparing only the blocks of the running tasks, under which the version
// is taken), and a refusal of the version whatever the state of the task that merges (the twin).
func TestAVersionThatMovesTheMergeAwayFromARunningTaskIsRefused(t *testing.T) {
	t.Parallel()
	blocks := []plan.Task{keyed(t, "a", "", []string{"implementer:a"}), keyed(t, "c", "", []string{"implementer:c"}, "a"),
		keyed(t, "d", "", []string{"tester:d"}, "c")}
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "c runs", true: "c is held"}[held], func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			if held {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "c"), "")
				})
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)

			result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...))

			want := intake.PlanRefused([]plan.Refusal{{Task: "c", Reason: "task c is running and is the task that merges, and this version makes task d need it, " +
				"which moves the merge away from it."}})
			if !reflect.DeepEqual(result.Refusal, want) {
				t.Fatalf("the version that adds d, needing the running c, = %+v, want refused with the one reason of c, %+v", result.Refusal, want)
			}
			if after := planStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(after.plan, before.plan) ||
				!slices.Equal(after.versions, before.versions) || after.outbox != before.outbox {
				t.Fatalf("the refused version left the plan %+v (versions %v, %d outbox rows), want it as it stood: %+v (versions %v, %d outbox rows)",
					after.plan, after.versions, after.outbox, before.plan, before.versions, before.outbox)
			}
		})
	}
	t.Run("the twin: c waits", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskWaiting})

		mustTake(t, "the version that adds d while c waits", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...)))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	})
}

func TestAVersionThatMovesTheBaseOfAStartedTaskIsRefused(t *testing.T) {
	t.Parallel()
	for _, state := range []record.TaskState{record.TaskRunning, record.TaskHeld} {
		t.Run(string(state), func(t *testing.T) { planBaseChange(t, state) })
	}
}

func TestAVersionMovesTheBaseOfAWaitingTaskAndNotOfAStartedOne(t *testing.T) {
	t.Parallel()
	planBaseChange(t, record.TaskWaiting)
	planBaseChange(t, record.TaskRunning)
}

// Removing the only task that needs c makes c the merging task. Its base
// moves from its join branch to main, even though its own block is unchanged.
func planBaseChange(t *testing.T, state record.TaskState) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	place := stepPlace(1)
	if state == record.TaskWaiting {
		place = record.TaskPlace{}
	}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer:a"}, agents: []claim.Agent{"rev-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"test-b"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: state, place: place},
		planTask{id: "d", steps: []string{"tester:d"}, agents: []claim.Agent{"test-d"}, needs: []string{"c"}, state: record.TaskWaiting})
	if state.RunningOrHeld() {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, "c"))
			return err
		})
	}
	result := applyFacts(t, pool, engine)("new-base", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"reviewer:a"}),
		keyed(t, "b", "", []string{"tester:b"}),
		keyed(t, "c", "", []string{"implementer:c"}, "a", "b")))
	_, kept := tasksOf(t, pool, engine, root.Key)["d"]
	if state == record.TaskWaiting {
		mustTake(t, "new base of the waiting task", result)
		if kept {
			t.Error("accepted plan kept removed task d")
		}
		stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
		if base, err := stored.BaseOf(root, "c"); err != nil || base != "main" {
			t.Errorf("base of task c = %q (error: %v), want main", base, err)
		}
		return
	}
	want := "task c has started on the base legion/LEGION-208.c.join, and this version would base it on main"
	if result.Refusal == nil || !strings.Contains(result.Refusal.Message, want) || !kept {
		t.Fatalf("the version returned refusal %+v, kept d = %t; want %q and the original plan", result.Refusal, kept, want)
	}
}

func TestAVersionThatNeedsTheMergingTaskAtItsRetroIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})
	result := applyFacts(t, pool, engine)("new-dependent", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "c", "Do c.", []string{"implementer:c"}),
		keyed(t, "d", "", []string{"tester:d"}, "c")))
	if result.Refusal == nil || !strings.Contains(result.Refusal.Message, "task c") || !strings.Contains(result.Refusal.Message, "task d") {
		t.Fatalf("the version returned %+v, want a refusal naming c and d", result.Refusal)
	}
	if _, ok := tasksOf(t, pool, engine, root.Key)["d"]; ok {
		t.Fatal("refused plan added task d")
	}
}

// keyedTesterStep seeds LEGION-208 standing in testing at generation 1, whose plan holds tasks a,
// `implementer reviewer:k`, which needs b and so is the task that merges, and b, `implementer
// tester:k`, the agent of key k named k (seedKeyed): a waits and b runs at its tester's step,
// step 2. The fixture explicitly starts that stored run under k's claim at entry 1, and writes
// its step report under the same claim. It answers the engine the test drives, the root and k's claim.
func keyedTesterStep(t *testing.T, pool *pgxpool.Pool) (*Engine, record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Testing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer:k"}, needs: []string{"b"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "tester:k"}, state: record.TaskRunning, place: stepPlace(2)})
	k := agentClaim(t, root.Key, "k")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: k, StepTask: "b", StepPlace: 2, Entry: 1})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, k,
		record.RunEntry{Entry: 1}, stepClock, true)
	return returnEngine(), root, k
}

// assertStepAndClaimAgree reads both directions from stored runs: the worker of b's tester
// step and the current run owned by that claim must identify b's step 2.
func assertStepAndClaimAgree(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, k claim.Token, when string) {
	t.Helper()
	var worker claim.Token
	var step record.RunningStep
	var found bool
	onTask(t, pool, engine, key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) (err error) {
		if worker, err = engine.taskWorkerOf(ctx, tx, s, claim.RoleTester); err != nil {
			return err
		}
		run, ran, err := claimRun(ctx, engine.store, tx, s.issue, worker)
		if err != nil {
			return err
		}
		for _, candidate := range s.issue.Running {
			if _, matches := record.RunOfStep([]record.Run{run}, key, candidate); ran && matches && run.Mark == record.RunOpen {
				step, found = candidate, true
			}
		}
		return nil
	})
	if worker != k || !found || step.Task != "b" || step.Place != stepPlace(2) {
		t.Fatalf("%s b's tester step reads the claim %s, whose running step is %+v (found %t), want k's claim %s, whose running step is b's step 2",
			when, worker, step, found, k)
	}
}

// A changed task count keeps the running step on its stored claim. Removing an unstarted task
// leaves b's tester on k, with the same run identity. Adding a task does the same.
func TestAVersionChangingTaskCountKeepsARunningStepsStoredClaim(t *testing.T) {
	t.Parallel()
	t.Run("version 2 removes a while b runs", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, root, k := keyedTesterStep(t, pool)
		assertStepAndClaimAgree(t, pool, engine, root.Key, k, "before version 2,")
		before := openRunOfScope(t, pool, engine, root.Key, "b", stepPlace(2))
		apply := applyFacts(t, pool, engine)
		bAlone := laterVersion(t, root.Key, root.Generation, 2, keyed(t, "b", "", []string{"implementer", "tester:k"}))

		mustTake(t, "version 2", apply("version-2", bAlone))
		assertStepAndClaimAgree(t, pool, engine, root.Key, k, "after version 2,")
		if after := openRunOfScope(t, pool, engine, root.Key, "b", stepPlace(2)); after != before {
			t.Fatalf("version 2 changed b's stored run from %+v to %+v", before, after)
		}
		tasks := tasksOf(t, pool, engine, root.Key)
		if b, ok := tasks["b"]; len(tasks) != 1 || !ok || b.State != record.TaskRunning {
			t.Fatalf("the plan after version 2 holds %+v, want b alone, still running", tasks)
		}
	})
	t.Run("a version that keeps several tasks is taken while b runs", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, root, k := keyedTesterStep(t, pool)

		mustTake(t, "the version that adds c", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", "", []string{"implementer", "reviewer:k"}, "b"), keyed(t, "b", "", []string{"implementer", "tester:k"}),
			keyed(t, "c", "", []string{"implementer"}, "a"))))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		assertStepAndClaimAgree(t, pool, engine, root.Key, k, "after the version that adds c,")
	})
}
