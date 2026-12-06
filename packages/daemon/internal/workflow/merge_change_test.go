package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version changes whether task c merges in three ways: its own merges, a new need on it,
// or the removal of the last task that needs it. Each row is one place c can stand, and each way is
// taken or refused as follows: taken where c has not started or is stopped, at a step, its retro or
// its merge, where a change of its own merges ends its stop and starts it at its first step;
// refused for its own merges once it runs or is done (RunningTaskChanged, TASK_DONE); refused for a
// need while c stands at its retro or its merge, which runs, waits for its agent, or is held
// (MergeOfStartedActChanged); and refused where c is done, its work did not merge, and no task
// would need it (DoneTaskWouldMerge). Whether c's work merged is its pull request's fact, so c done
// at its merge with an open pull request, or with none, did not merge. A refused version writes
// nothing.
//
// The faults it catches are a need taken on a task whose retro or merge started, a need refused on
// a task stopped at its retro or merge, and a merge read from the task's place (its controls:
// mergeChangeRefusals taking a need at a started retro, under which the retro rows fail;
// mergeChangeRefusals refusing a stopped task at its retro or merge too, under which the stopped
// rows at the retro and the merge fail; and WorkMerged read as done at the merge, under
// which the row of the open pull request fails).
func TestAVersionThatChangesWhetherATaskMergesFollowsItsState(t *testing.T) {
	t.Parallel()
	step := stepPlace(1)
	var noPlace record.TaskPlace
	const runningChange = "task c is running, so a later version can change only its text"
	const unmerged = "task c is done and its work did not merge"
	const atItsRetro = "task c stands at its retro, which runs, waits for its agent, or is held"
	const atItsMerge = "task c stands at its merge, which runs, waits for its agent, or is held"
	for _, at := range []struct {
		name    string
		state   record.TaskState
		place   record.TaskPlace
		pr      record.PullRequestState
		a, b, c string // refusal words; empty means taken
	}{
		{"not started", record.TaskWaiting, noPlace, "", "", "", ""},
		{"stopped", record.TaskStopped, step, "", "", "", ""},
		{"stopped at retro", record.TaskStopped, atRetro, "", "", "", ""},
		{"stopped at merge", record.TaskStopped, atMerge, "", "", "", ""},
		{"step running", record.TaskRunning, step, "", runningChange, "", ""},
		{"step held", record.TaskHeld, step, "", runningChange, "", ""},
		{"retro started", record.TaskRunning, atRetro, "", runningChange, atItsRetro, atItsRetro},
		{"retro held", record.TaskHeld, atRetro, "", runningChange, atItsRetro, atItsRetro},
		{"merge started", record.TaskRunning, atMerge, "", runningChange, atItsMerge, atItsMerge},
		{"merge held", record.TaskHeld, atMerge, "", runningChange, atItsMerge, atItsMerge},
		{"done merged", record.TaskDone, atMerge, record.PullRequestMerged, "TASK_DONE", "", ""},
		{"done unmerged at last step", record.TaskDone, step, "", "TASK_DONE", "", unmerged},
		{"done at merge with open PR", record.TaskDone, atMerge, record.PullRequestOpen, "TASK_DONE", "", unmerged},
		{"done at merge without PR", record.TaskDone, atMerge, "", "TASK_DONE", "", unmerged},
	} {
		for _, change := range []struct {
			name, refusal string
		}{
			{"own merges", at.a}, {"new need", at.b}, {"last needer removed", at.c},
		} {
			t.Run(at.name+"/"+change.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				standing := phase.Implementing
				switch {
				case at.state == record.TaskWaiting:
					standing = phase.Admitted
				case at.place == atRetro:
					standing = phase.Retro
				case at.place == atMerge:
					standing = phase.Merging
				}
				root := stepRoot(t, pool, standing)
				c := keyed(t, "c", "", []string{"implementer:c"})
				d := keyed(t, "d", "", []string{"tester:d"}, "c")
				state := at.state
				if state == record.TaskHeld {
					state = record.TaskRunning
				}
				rows := []planTask{{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: state, place: at.place}}
				// A done unmerged task already has a needer. Its new need comes from a second task.
				hadNeeder := change.name != "new need" || at.state == record.TaskDone && at.pr != record.PullRequestMerged
				if hadNeeder {
					rows = append(rows, planTask{id: "d", steps: []string{"tester:d"}, agents: []claim.Agent{"tester"}, needs: d.Needs, state: record.TaskWaiting})
				}
				seedTasks(t, pool, root.Key, root.Generation, rows...)
				if at.state == record.TaskHeld || at.pr != "" {
					seedRecord(t, pool, func(tx pgx.Tx) error {
						store := record.NewStore()
						if at.state == record.TaskHeld {
							return store.HoldTask(t.Context(), tx, root.Key, root.Generation, "c", record.HoldForChildren)
						}
						_, err := store.AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, "c")
						return err
					})
				}
				if at.pr != "" {
					branch := tasksOf(t, pool, engine, root.Key)["c"].Branch
					seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 41, Branch: branch, Base: "main", State: at.pr})
				}

				next := []plan.Task{c}
				switch change.name {
				case "own merges":
					next[0].Merges = true
					next = append(next, d)
				case "new need":
					next = append(next, d)
					if hadNeeder {
						next = append(next, keyed(t, "e", "", []string{"reviewer:e"}, "c"))
					}
				}
				before := planStandingOf(t, pool, engine, root.Key, root.Generation)
				result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, next...))
				after := planStandingOf(t, pool, engine, root.Key, root.Generation)
				if change.refusal == "" {
					mustTake(t, "version 2", result)
					if after.plan.Version.Version != 2 {
						t.Fatalf("stored version = %d, want 2", after.plan.Version.Version)
					}
					want, place := at.state, at.place
					if want == record.TaskStopped && change.name == "own merges" {
						want, place = record.TaskRunning, step
					}
					tasks := tasksIn(after.plan)
					assertTask(t, tasks, "c", want, place)
					if merges := slices.Contains(after.plan.Merging(), "c"); merges != (change.name != "new need") {
						t.Fatalf("task c merges under version 2: %t, after %s", merges, change.name)
					}
					if at.pr == record.PullRequestMerged && change.name == "new need" {
						assertTask(t, tasks, "d", record.TaskRunning, step)
					}
					return
				}
				assertMergeVersionRefusal(t, result, change.refusal)
				if !reflect.DeepEqual(after, before) {
					t.Fatal("the refused version changed the stored plan, issue or outbox")
				}
			})
		}
	}
}

func assertMergeVersionRefusal(t *testing.T, result intake.Result, words string) {
	t.Helper()
	if result.Refusal == nil || !result.Unspent {
		t.Fatalf("version = %+v, want an unspent refusal for %q", result, words)
	}
	refusal := result.Refusal
	if words == "TASK_DONE" {
		if refusal.Code != words || !strings.Contains(refusal.Message, "task c") || len(refusal.Reasons) != 0 {
			t.Fatalf("refusal = %+v, want TASK_DONE naming task c and no other reason", refusal)
		}
		return
	}
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 || refusal.Reasons[0].Task != "c" ||
		!strings.Contains(refusal.Reasons[0].Reason, words) {
		t.Fatalf("refusal = %+v, want one PLAN_REFUSED reason for task c containing %q", refusal, words)
	}
}

// A task whose block says merges="true" merges whatever needs it, so a version that adds a need on
// it at its retro, or removes that need again, changes nothing of its merge and is taken: d waits,
// and once d is gone c still merges, at its retro.
//
// The fault it catches is a need read as a change of the merge of a task that merges by its own
// attribute (its control: mergeChangeRefusals comparing whether the task is needed, not whether it
// merges, under which the first version is refused).
func TestANeedDoesNotChangeTheMergeOfATaskThatSaysItMerges(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: atRetro, merges: true})
	c := keyed(t, "c", "", []string{"implementer:c"})
	c.Merges = true
	d := keyed(t, "d", "", []string{"tester:d"}, "c")
	apply := applyFacts(t, pool, engine)
	mustTake(t, "add a need on c at its retro", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, c, d)))
	assertTask(t, tasksOf(t, pool, engine, root.Key), "d", record.TaskWaiting, record.TaskPlace{})
	mustTake(t, "remove the last need on c at its retro", apply("version-3", laterVersion(t, root.Key, root.Generation, 3, c)))
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	assertTask(t, tasksIn(stored), "c", record.TaskRunning, atRetro)
	id, _ := record.TaskOf("d")
	if _, ok := stored.TaskOf(id); ok || !slices.Equal(stored.Merging(), []string{"c"}) {
		t.Fatalf("after removing d, tasks = %+v, merging = %v; want c alone, still merging", stored.Tasks, stored.Merging())
	}
}
