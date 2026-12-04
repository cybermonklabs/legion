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

// A later plan can add a need on a task at a working step. The task ends at its last step
// without a retro, and the dependent task starts. The first task keeps its branch and pull
// request; the issue's merge pull request is the dependent task's once it has one.
//
// The control refuses any new need on a running task that merges, including c at its step.
func TestAVersionThatAddsANeedOnATaskAtAStepIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, "c")
		return err
	})
	branch := tasksOf(t, pool, engine, root.Key)["c"].Branch
	seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 41, Branch: branch, Base: "main", State: record.PullRequestOpen})

	mustTake(t, "the version that adds d, needing the running c", applyFacts(t, pool, engine)("version-2",
		laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "c", "", []string{"implementer:c"}), keyed(t, "d", "", []string{"tester:d"}, "c"))))

	assertTask(t, tasksOf(t, pool, engine, root.Key), "d", record.TaskWaiting, record.TaskPlace{})
	checkPRs := func(wantMerge int) {
		t.Helper()
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			pr, err := engine.store.PullRequestOfTask(ctx, tx, issue.Key, "c")
			if err != nil {
				return err
			}
			if pr == nil || pr.Number != 41 || pr.Branch != branch {
				t.Fatalf("task c's pull request = %+v, want #41 on %s", pr, branch)
			}
			merge, err := engine.store.MergePullRequestRow(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if wantMerge == 0 && merge != nil || wantMerge != 0 && (merge == nil || merge.Number != wantMerge || merge.Task != "d") {
				t.Fatalf("merge pull request = %+v, want number %d (0 means none)", merge, wantMerge)
			}
			return nil
		})
	}
	checkPRs(0)

	taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	tasks := tasksIn(stored)
	assertTask(t, tasks, "c", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskRunning, stepPlace(1))
	if id, ok := stored.TaskOfBranch(root.Key, branch); !ok || id != "c" || tasks["c"].Branch != branch {
		t.Fatalf("branch %q maps to task %q (%t), want c with its branch unchanged", branch, id, ok)
	}
	seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 42, Branch: tasks["d"].Branch, Base: "main", State: record.PullRequestOpen})
	checkPRs(42)
}

// A later plan can add a need on a task that has not started, without starting either task
// before its needs are done.
func TestAVersionThatAddsANeedOnAWaitingTaskIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	blocks := []plan.Task{
		keyed(t, "a", "", []string{"implementer:a"}),
		keyed(t, "c", "", []string{"implementer:c"}, "a"),
		keyed(t, "d", "", []string{"tester:d"}, "c"),
	}
	mustTake(t, "the version that adds d while c waits", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...)))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
}

// Adding a need on a task at its retro would remove that task's merge. The version is refused
// while the retro starts or is held, and the refusal leaves the plan and its queued work intact.
func TestAVersionThatMovesTheMergeAwayFromARunningTaskIsRefused(t *testing.T) {
	t.Parallel()
	blocks := []plan.Task{
		keyed(t, "a", "", []string{"implementer:a"}),
		keyed(t, "c", "", []string{"implementer:c"}, "a"),
		keyed(t, "d", "", []string{"tester:d"}, "c"),
	}
	for _, tc := range []struct {
		name string
		held bool
	}{{name: "c runs"}, {name: "c is held", held: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Retro)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: atRetro})
			if tc.held {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().HoldTask(t.Context(), tx, root.Key, root.Generation, "c", "")
				})
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)
			result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...))
			want := intake.PlanRefused([]plan.Refusal{intake.MergeOfStartedActChanged("c", "retro", tc.held)})
			if !reflect.DeepEqual(result.Refusal, want) {
				t.Fatalf("adding d, which needs c, = %+v, want %+v", result.Refusal, want)
			}
			if after := planStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(after.plan, before.plan) ||
				!slices.Equal(after.versions, before.versions) || after.outbox != before.outbox {
				t.Fatalf("the refused version left %+v (versions %v, %d outbox rows), want %+v (versions %v, %d outbox rows)",
					after.plan, after.versions, after.outbox, before.plan, before.versions, before.outbox)
			}
		})
	}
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
	// d makes c a task that d needs, so c's work no longer merges by itself, and the version is
	// refused for c's started retro alone (mergeChangeRefusals), as
	// TestAVersionThatMovesTheMergeAwayFromARunningTaskIsRefused shows for a plan of three tasks.
	want := intake.PlanRefused([]plan.Refusal{intake.MergeOfStartedActChanged("c", "retro", false)})
	if !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the version returned %+v, want %+v", result.Refusal, want)
	}
	if _, ok := tasksOf(t, pool, engine, root.Key)["d"]; ok {
		t.Fatal("refused plan added task d")
	}
}
