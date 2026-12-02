package workflow

import (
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
// role (startClaims) name its agent no more often than before.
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
					return record.NewStore().HoldTask(t.Context(), tx, root.Key, root.Generation, "c", "")
				})
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)

			result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...))

			want := intake.PlanRefused([]plan.Refusal{{Task: "c", Reason: "task c is running and is the task that merges, and this version makes task d need it, " +
				"which moves the merge away from it. Stop it with stop_task before you give it a task that needs it."}})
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
			_, err := record.NewStore().AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, "c")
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
		if base, join, err := stored.BaseOf(root, "c"); err != nil || base != "main" || join {
			t.Errorf("base of task c = %q (join: %t, error: %v), want main", base, join, err)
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
