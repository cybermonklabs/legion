package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func applyOwnersCall(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, "api", id, asRead(t, pool, fact), admission.engine, admission)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("apply %s = %+v (%v), refusal %+v; want it taken", id, result, err, result.Refusal)
	}
}

func asRead(t *testing.T, pool *pgxpool.Pool, fact intake.Fact) intake.Fact {
	t.Helper()
	given, ok := fact.(intake.PlanGiven)
	if !ok || given.Held.ArtifactID != "" {
		return fact
	}
	if stored := storedPlanAt(t, pool, given.Issue, given.Generation); stored != nil && stored.Version.ArtifactID != "" {
		given.Held = intake.HeldPlan{ArtifactID: stored.Version.ArtifactID, Version: stored.Version.Version}
	}
	return given
}

func taskOf(t *testing.T, pool *pgxpool.Pool, key string) record.PlanTask {
	t.Helper()
	stored := storedPlanAt(t, pool, key, 1)
	if stored == nil || len(stored.Tasks) != 1 {
		t.Fatalf("the plan of %s = %+v, want one task", key, stored)
	}
	return stored.Tasks[0]
}

func TestAStopBeforeTheFirstStepReadsTheTasksOfThePlanThatStepWalks(t *testing.T) {
	t.Parallel()
	done := record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	stop := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, task string) (intake.Result, error) {
		t.Helper()
		return applyRankedFact(t, context.Background(), pool, "api", "stop-"+task,
			intake.TaskStopped{Issue: pathsRoot, Task: task, By: architectClaim(t, pathsRoot), Generation: 2}, admission.engine, admission)
	}
	readmit := func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
		t.Helper()
		confirmNeverMerged(t, pool, pathsRoot)
		apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: pathsRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", StatusChanged: true, Title: "root", Rank: "A", HandedOver: handed}, admission.engine)
		if got := issue(t, pool, pathsRoot); got.Generation != 2 || got.Phase != phase.Admitted || got.LingerUntil != nil {
			t.Fatalf("re-admitted %s = %#v, want generation 2 at admitted with no linger: the fixture must re-admit the root", pathsRoot, got)
		}
	}
	t.Run("before the copy a stop of default is refused naming both independent tasks", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmit(t, pool, admission)

		result, err := stop(t, pool, admission, plan.DefaultTask)

		if want := intake.TaskNotFound(pathsRoot, plan.DefaultTask, []string{"a", "b"}); err != nil || !reflect.DeepEqual(result.Refusal, want) {
			t.Fatalf("the stop of default = %+v, %v; want %+v and no error", result.Refusal, err, want)
		}
		if got := storedPlanAt(t, pool, pathsRoot, 2); got != nil {
			t.Fatalf("the plan of %s at generation 2 after the refused stop = %+v, want none: the stop changed nothing", pathsRoot, got)
		}
		if got := issue(t, pool, pathsRoot); got.Phase != phase.Admitted || got.Hold != nil {
			t.Fatalf("%s after the refused stop stands in %s (hold %+v), want admitted with no hold", pathsRoot, got.Phase, got.Hold)
		}
	})
	t.Run("control: with no owner plan the default task can be stopped", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedDefaultPlan(t, pool, pathsRoot, 1)
		readmit(t, pool, admission)

		refused, err := stop(t, pool, admission, "a")
		if want := intake.TaskNotFound(pathsRoot, "a", []string{plan.DefaultTask}); err != nil || !reflect.DeepEqual(refused.Refusal, want) {
			t.Fatalf("the stop of a on the default plan = %+v, %v; want %+v and no error", refused.Refusal, err, want)
		}
		if got := storedPlanAt(t, pool, pathsRoot, 2); got != nil {
			t.Fatalf("the plan of %s at generation 2 after the refused stop = %+v, want none", pathsRoot, got)
		}

		result, err := stop(t, pool, admission, plan.DefaultTask)

		if err != nil || result.Refusal != nil {
			t.Fatalf("the stop of default = %+v, %v; want it taken", result.Refusal, err)
		}
		stored := storedPlanAt(t, pool, pathsRoot, 2)
		if stored == nil || stored.Version.Source != record.PlanSourceDefault || len(stored.Tasks) != 1 {
			t.Fatalf("the plan of %s at generation 2 = %+v, want the default steps alone", pathsRoot, stored)
		}
		if task, ok := stored.TaskOf("default"); !ok || task.State != record.TaskStopped {
			t.Fatalf("task default of %s at generation 2 = %+v, want it stopped", pathsRoot, task)
		}
		if got := issue(t, pool, pathsRoot); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Admitted || got.Hold.Reason != record.HoldTaskStopped {
			t.Fatalf("%s after the stop stands in %s (hold %+v), want held from admitted for its stopped task", pathsRoot, got.Phase, got.Hold)
		}
	})
	t.Run("a stop of one independent task copies the plan and leaves its sibling waiting", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		old := seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmit(t, pool, admission)

		result, err := stop(t, pool, admission, "a")
		if err != nil || result.Refusal != nil {
			t.Fatalf("the stop of a = %+v, %v; want it taken", result.Refusal, err)
		}
		stored := storedPlanAt(t, pool, pathsRoot, 2)
		if stored == nil || stored.Version.Source != record.PlanSourceOwner || stored.Version.ArtifactID != old.Version.ArtifactID ||
			len(stored.Tasks) != 2 || !stored.TaskMerges("a") || !stored.TaskMerges("b") {
			t.Fatalf("the plan of %s at generation 2 = %+v, want the copied owner plan with both tasks due their own merge", pathsRoot, stored)
		}
		a, okA := stored.TaskOf("a")
		b, okB := stored.TaskOf("b")
		if !okA || !okB || a.State != record.TaskStopped || b.State != record.TaskWaiting {
			t.Fatalf("the tasks of %s at generation 2 = %+v, want a stopped and b waiting", pathsRoot, stored.Tasks)
		}
		assertPlanUnchanged(t, pool, pathsRoot, 1, old)
	})
	t.Run("control: a stop of a, where b needs a, stops a", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done, "a")
		readmit(t, pool, admission)

		result, err := stop(t, pool, admission, "a")

		if err != nil || result.Refusal != nil {
			t.Fatalf("the stop of a = %+v, %v; want it taken", result.Refusal, err)
		}
		stored := storedPlanAt(t, pool, pathsRoot, 2)
		if stored == nil || stored.Version.Source != record.PlanSourceOwner {
			t.Fatalf("the plan of %s at generation 2 = %+v, want its owner's plan, copied", pathsRoot, stored)
		}
		a, okA := stored.TaskOf("a")
		b, okB := stored.TaskOf("b")
		if !okA || !okB || a.State != record.TaskStopped || b.State != record.TaskWaiting {
			t.Fatalf("the tasks of %s at generation 2 = %+v, want a stopped and b waiting", pathsRoot, stored.Tasks)
		}
	})
}
