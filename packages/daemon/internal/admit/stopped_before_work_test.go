package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func ownersVersion(t *testing.T, key string, version int, text string) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: key, Generation: 1, GivenBy: architectClaim(t, pathsRoot), Plan: plan.Plan{ArtifactID: pathsArtifact, Version: version,
		Tasks: []plan.Task{{ID: "a", Text: text, Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}}}}}
}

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

func implementerEntries(t *testing.T, pool *pgxpool.Pool, key string) []int64 {
	t.Helper()
	var entries []int64
	for _, got := range effects(t, pool) {
		if request, ok := got.payload.(record.SuperviseRequest); ok && got.issue == key && request.Op == "start" && request.Role == claim.RoleImplementer {
			entries = append(entries, request.Entry)
		}
	}
	return entries
}

func stopWaitingTask(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	applyOwnersCall(t, pool, admission, "plan-v1", ownersVersion(t, key, 1, "Build the widget."))
	applyOwnersCall(t, pool, admission, "stop", intake.TaskStopped{Issue: key, Task: "a", By: architectClaim(t, pathsRoot), Generation: 1})
	got, task := issue(t, pool, key), taskOf(t, pool, key)
	if got.Phase != phase.Held || !reflect.DeepEqual(got.Hold, &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped, Since: new(fixedNow)}) ||
		task.State != record.TaskStopped || task.Place != (record.TaskPlace{}) {
		t.Fatalf("the premise: %s stands in %s (hold %+v), its task a %s at %+v, want it held from admitted for task a since %s, stopped at no act",
			key, got.Phase, got.Hold, task.State, task.Place, fixedNow)
	}
	if starts := workerStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("the premise: the worker starts of %s = %v, want none before its first step", key, starts)
	}
}

func assertWaitsForItsFirstStep(t *testing.T, pool *pgxpool.Pool, key, when string) {
	t.Helper()
	got, task := issue(t, pool, key), taskOf(t, pool, key)
	if got.Phase != phase.Admitted || got.Hold != nil {
		t.Fatalf("%s %s stands in %s (hold %+v), want admitted with no hold, waiting for its first step", key, when, got.Phase, got.Hold)
	}
	if task.State != record.TaskWaiting || task.Place != (record.TaskPlace{}) || task.StoppedReason != "" || task.Counts.Pass != 0 {
		t.Fatalf("task a of %s %s = %+v, want it waiting at no act with no stop reason and no pass", key, when, task)
	}
	if starts := workerStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("the worker starts of %s %s = %v, want none", key, when, starts)
	}
}

func assertStartsItsFirstStepOnce(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	got, task := issue(t, pool, key), taskOf(t, pool, key)
	if got.Phase != phase.Implementing || got.Hold != nil {
		t.Fatalf("%s stands in %s (hold %+v), want implementing, the first step of its plan", key, got.Phase, got.Hold)
	}
	if task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) || task.Counts.Pass != 0 {
		t.Fatalf("task a of %s = %+v, want it running at step 1 with no pass counted", key, task)
	}
	if got, want := workerStarts(t, pool, key), []string{"implementer/implementing@1"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the worker starts of %s = %v, want %v, once", key, got, want)
	}
}

func TestATaskStoppedBeforeItsFirstStepWaitsForWhatStartsThatStep(t *testing.T) {
	t.Parallel()
	const blocker = "LEGION-BLOCKER"
	openGate := intake.GateRegistered{Issue: pathsRoot, ArtifactID: "artifact-root", Version: 1, ApprovedVersion: 1,
		ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}}
	for _, end := range []struct {
		name string
		end  func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{"a later version that changes the task", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			applyOwnersCall(t, pool, admission, "plan-v2", ownersVersion(t, pathsRoot, 2, "Build the widget, and its manual."))
		}},
		{"a person's todo", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: pathsRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: pathsRoot, Rank: "A", HandedOver: handed}, admission.engine)
		}},
	} {
		t.Run("a root whose design gate is closed, after "+end.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedSlotted(t, pool, pathsRoot, "A")
			stopWaitingTask(t, pool, admission, pathsRoot)

			end.end(t, pool, admission)

			assertWaitsForItsFirstStep(t, pool, pathsRoot, "with its design gate closed")
			applyFact(t, pool, admission, "root-gate", openGate)
			assertStartsItsFirstStepOnce(t, pool, pathsRoot)
		})
	}

	t.Run("a child that waits on an unfinished issue, after a later version that changes the task", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedSlottedInPhase(t, pool, testProject, pathsRoot, "A", phase.Implementing, nil)
		seedGate(t, pool, record.DesignGate{Issue: pathsRoot, ArtifactID: "artifact-root", LatestVersion: 1, ApprovedVersion: new(1)})
		parent := pathsRoot
		putIssue(t, pool, record.Issue{Key: pathsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: pathsRoot,
			Project: testProject, Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", LastDispatchSeq: 1})
		seedMirrorChild(t, pool, pathsChild, "todo", pathsRoot, blocker)
		seedMirror(t, pool, blocker, "in_progress")
		stopWaitingTask(t, pool, admission, pathsChild)

		applyOwnersCall(t, pool, admission, "plan-v2", ownersVersion(t, pathsChild, 2, "Build the widget, and its manual."))

		assertWaitsForItsFirstStep(t, pool, pathsChild, "while the issue it waits on is open")
		applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
			Status: "done", Title: blocker, Rank: "Z"}, engineStub{})
		assertStartsItsFirstStepOnce(t, pool, pathsChild)
	})

	t.Run("control: a task whose work ran starts again at its first step at once", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedSlotted(t, pool, pathsRoot, "A")
		seedGate(t, pool, record.DesignGate{Issue: pathsRoot, ArtifactID: "artifact-root", LatestVersion: 1, ApprovedVersion: new(1)})
		applyOwnersCall(t, pool, admission, "plan-v1", ownersVersion(t, pathsRoot, 1, "Build the widget."))
		assertStartsItsFirstStepOnce(t, pool, pathsRoot)
		first := implementerEntries(t, pool, pathsRoot)
		applyOwnersCall(t, pool, admission, "stop", intake.TaskStopped{Issue: pathsRoot, Task: "a", By: architectClaim(t, pathsRoot), Generation: 1})
		if got := issue(t, pool, pathsRoot); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Implementing {
			t.Fatalf("the premise: %s stands in %s (hold %+v), want it held from implementing for its stopped task", pathsRoot, got.Phase, got.Hold)
		}

		applyOwnersCall(t, pool, admission, "plan-v2", ownersVersion(t, pathsRoot, 2, "Build the widget, and its manual."))

		got, task := issue(t, pool, pathsRoot), taskOf(t, pool, pathsRoot)
		if got.Phase != phase.Implementing || got.Hold != nil {
			t.Fatalf("%s stands in %s (hold %+v) after version 2, want implementing at once, the first step of its plan", pathsRoot, got.Phase, got.Hold)
		}
		if task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) || task.Counts.Pass != 1 {
			t.Fatalf("task a after version 2 = %+v, want it running at step 1 with its pass raised to 1", task)
		}
		if entries := implementerEntries(t, pool, pathsRoot); len(first) != 1 || len(entries) == 0 || entries[len(entries)-1] <= first[0] {
			t.Fatalf("the implementer's start entries = %v after version 2 (%v before the stop), want its newest start at a raised entry", entries, first)
		}
	})
}

func TestAStopBeforeTheFirstStepReadsTheTasksOfThePlanThatStepWalks(t *testing.T) {
	t.Parallel()
	done := record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	stop := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, task string) (intake.Result, error) {
		t.Helper()
		return applyRankedFact(t, context.Background(), pool, "api", "stop-"+task,
			intake.TaskStopped{Issue: pathsRoot, Task: task, By: architectClaim(t, pathsRoot), Generation: 2}, admission.engine, admission)
	}
	t.Run("before the copy a stop of default is refused naming both independent tasks", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmitPathsRoot(t, pool, admission)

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
		readmitPathsRoot(t, pool, admission)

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
		readmitPathsRoot(t, pool, admission)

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
		readmitPathsRoot(t, pool, admission)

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
