package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func mergingTasksOf(t *testing.T, f *attestationFixture) []string {
	t.Helper()
	var merging []string
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		merging = stored.MergingTasks()
		return nil
	})
	return merging
}

func assertAtItsOwnMerge(t *testing.T, tasks map[string]record.PlanTask, task string) {
	t.Helper()
	got, ok := tasks[task]
	if !ok || got.State != record.TaskRunning || got.Place.Kind != record.PlaceMerge && got.Place.Kind != record.PlaceRetro {
		t.Fatalf("task %s = %+v, want it running at its own retro and merge: only checkers need its work, so it merges it itself", task, got)
	}
}

func TestAProducerWhoseConsumerOnlyChecksKeepsItsOwnMergeAndHoldsWhileItIsUnmerged(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"}, state: record.TaskWaiting})
	if got := mergingTasksOf(t, f); len(got) != 1 || got[0] != "a" {
		t.Fatalf("the merging tasks are %v, want a alone: its only consumer t checks, so it takes no merge", got)
	}
	mustTake(t, "A's implementer's pass", f.complete("a", claim.RoleImplementer, "impl-a", "pass", "a-implemented"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if a := tasks["a"]; a.State == record.TaskDone || a.State == record.TaskPassed {
		t.Fatalf("A after its implementer's pass = %+v, want it held for its own merge, not finished", a)
	}
	mustTake(t, "T's tester's pass", f.complete("t", claim.RoleTester, "test-t", "pass", "t-tested"))
	tasks = tasksOf(t, f.pool, f.engine, f.issue.Key)
	a, ta := tasks["a"], tasks["t"]
	if a.State != record.TaskRunning || a.Place.Kind == record.PlaceStep {
		t.Fatalf("A after the check of its work = %+v, want it running at its own unfinished merge", a)
	}
	if ta.State == record.TaskDone {
		t.Fatalf("T, which owes no merge, = %+v, want it not done while the work it checked is undelivered", ta)
	}
	if ta.Place.Kind == record.PlaceMerge || ta.Place.Kind == record.PlaceRetro {
		t.Fatalf("T = %+v, want it off any merge: a check-only consumer takes no merge from the producer it needs", ta)
	}
}

func TestAChainOfProducersMergesOnceAtItsEndAndItsReadOnlyDependentTakesNoMerge(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "r", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-r"}, needs: []string{"c"}, state: record.TaskWaiting})
	if got := mergingTasksOf(t, f); len(got) != 1 || got[0] != "c" {
		t.Fatalf("the merging tasks of the chain are %v, want c alone: a and b are carried by the producer that needs them, "+
			"and the read-only dependent r takes no merge", got)
	}
	mustTake(t, "A's implementer's pass", f.complete("a", claim.RoleImplementer, "impl-a", "pass", "a-implemented"))
	deliverStart(t, f.pool, f.issue.Key, "b", claim.RoleImplementer)
	mustTake(t, "B's implementer's pass", f.complete("b", claim.RoleImplementer, "impl-b", "pass", "b-implemented"))
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementer's pass", f.complete("c", claim.RoleImplementer, "impl-c", "pass", "c-implemented"))
	deliverStart(t, f.pool, f.issue.Key, "r", claim.RoleReviewer)
	mustTake(t, "R's reviewer's pass", f.complete("r", claim.RoleReviewer, "rev-r", "pass", "r-reviewed"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if c := tasks["c"]; c.State != record.TaskRunning ||
		c.Place.Kind == record.PlaceStep && c.StepWait != record.StepWaitAttestation {
		t.Fatalf("C at the end of the chain = %+v, want it running at its merge gate or at its own unfinished merge, not finished", c)
	}
	for _, id := range []string{"a", "b"} {
		if task := tasks[id]; task.Place.Kind == record.PlaceMerge || task.Place.Kind == record.PlaceRetro {
			t.Fatalf("%s of the chain = %+v, want it off any merge: the producer that needs it carries its work", id, task)
		}
	}
	if r := tasks["r"]; r.Place.Kind == record.PlaceMerge || r.Place.Kind == record.PlaceRetro {
		t.Fatalf("the read-only dependent r = %+v, want it off any merge", r)
	}
}

func TestTheMergeRuleKeepsAMergerItsPullAndTheDeliveredHeadOfTheWorkItCarried(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedTaskPRs(t, pool, root.Key, "a", "t")
	var stored *record.StoredPlan
	var bound *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		if stored, err = records.Plan(t.Context(), tx, root.Key, root.Generation); err != nil {
			return err
		}
		bound, err = records.MergeRunPullRequestRowOfTask(t.Context(), tx, root.Key, "t")
		return err
	})
	if !stored.TaskMerges("t") {
		t.Fatalf("T, which already stands at its merge, = %+v, want it still merging: a merger that runs is not relaunched elsewhere",
			stored.Tasks)
	}
	if bound == nil || bound.Task != "t" {
		t.Fatalf("the pull request bound to the merge of T = %+v, want the one its merge holds, not discarded", bound)
	}
	if stored.TaskMerges("a") {
		t.Fatal("A, whose steps passed with its work carried into T's merge, was given a merge of its own: " +
			"a head already delivered is not merged again")
	}
	onTask(t, pool, engine, root.Key, "t", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		if got := s.walk.Line[len(s.walk.Line)-1]; got != phase.Merging {
			t.Fatalf("T's line ends at %s, want it to end at merging", got)
		}
		return nil
	})
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		for _, p := range s.walk.Line {
			if p == phase.Merging {
				t.Fatalf("A's line = %v, want no merge added to work that already passed its steps", s.walk.Line)
			}
		}
		return nil
	})
}
