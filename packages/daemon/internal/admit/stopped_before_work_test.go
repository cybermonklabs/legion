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

// ownersVersion is register_plan's fact for key at generation 1: version of pathsArtifact, its one
// task a with text and the steps implementer and reviewer, given by the architect of pathsRoot, the
// owner of every issue of these tests, as the route records it.
func ownersVersion(t *testing.T, key string, version int, text string) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: key, Generation: 1, GivenBy: architectClaim(t, pathsRoot), Plan: plan.Plan{ArtifactID: pathsArtifact, Version: version,
		Tasks: []plan.Task{{ID: "a", Text: text, Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}}}}}
}

// applyOwnersCall applies fact as the route of an owner's call applies it, and fails unless the
// workflow took it: no refusal, and spent. Admission runs its pass after it where the pass rule
// (Admission.Apply) gives one. A plan given carries the read of the plan in force register_plan
// makes before its fact (asRead).
func applyOwnersCall(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, "api", id, asRead(t, pool, fact), admission.engine, admission)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("apply %s = %+v (%v), want it taken", id, result, err)
	}
}

// asRead is fact, where it is a plan given that carries no read of the plan in force
// (intake.PlanGiven.Held), with the read register_plan makes before its fact (api's heldAt): the
// version in force at its generation where it names a document. The tasks of every plan these
// tests give name no part, parent or owner, so the read of their blocks holds none, and the version
// is the whole of it.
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

// taskOf is the one task of key's plan at generation 1, which the test fails without.
func taskOf(t *testing.T, pool *pgxpool.Pool, key string) record.PlanTask {
	t.Helper()
	stored := storedPlanAt(t, pool, key, 1)
	if stored == nil || len(stored.Tasks) != 1 {
		t.Fatalf("the plan of %s = %+v, want one task", key, stored)
	}
	return stored.Tasks[0]
}

// implementerEntries is the phase entry of each start of key's implementer, oldest first.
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

// stopWaitingTask has key take its owner's version 1 before its first step, and then has the owner
// stop task a there (stop_task). It fails unless key then stands held from admitted for the stopped
// task, task a stopped at no act, and no worker of key started.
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

// assertWaitsForItsFirstStep fails unless key stands at admitted with no hold, its task a waiting at
// no act with no stop reason and no pass counted, and no worker of key started: what is still to
// open (when) holds its first step.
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

// assertStartsItsFirstStepOnce fails unless key stands in implementing, the first step of its plan,
// with no hold, its task a running at step 1 with no pass counted (the first start of its work, not
// a restart), and the implementer's start of generation 1 is the one worker start key has had.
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

// A task stopped before its first step went out never ran, so neither a later version of its plan
// that changes it nor a person's todo on its root starts that step: each ends the stop, and the task
// goes back the way a task that was never stopped goes into its first step, where the design gate,
// the waiting line and admission decide when it starts. A root whose design gate is closed stays at
// admitted with no worker started, and the approval that opens the gate starts its first step,
// once. A child that waits on an unfinished Dispatch issue stays at admitted with no worker started,
// and the close of that issue starts its first step, once. The control is a task whose work ran: it
// is stopped at its first step, and a later version that changes it starts it again there at once,
// its pass raised, as a stopped task restarts.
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

// A stop before the first step of a re-admitted root reads the tasks of the plan that step would
// walk (the workflow's taskStopped and selectFirstPlan). Where the root's earlier plan is a and b
// with no needs, which that step does not copy (record.CanCarryPlan), the plan is the project's
// default steps: the owner's stop of a is refused TASK_NOT_FOUND naming the one task default and
// changes nothing, and a stop of default stops it, the root held from admitted for the stop. The
// control is the same plan where b needs a, which the first step copies: a stop of a stops a.
//
// Before, the stop of a was taken on the earlier plan's tasks, the first step then wrote the
// default steps, and the read of task a on them failed the fact; and the stop of default was
// refused naming a and b.
func TestAStopBeforeTheFirstStepReadsTheTasksOfThePlanThatStepWalks(t *testing.T) {
	t.Parallel()
	done := record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	stop := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, task string) (intake.Result, error) {
		t.Helper()
		return applyRankedFact(t, context.Background(), pool, "api", "stop-"+task,
			intake.TaskStopped{Issue: pathsRoot, Task: task, By: architectClaim(t, pathsRoot), Generation: 2}, admission.engine, admission)
	}
	t.Run("a stop of a, a task of an earlier plan the first step does not copy, is refused naming default", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmitPathsRoot(t, pool, admission)

		result, err := stop(t, pool, admission, "a")

		if want := intake.TaskNotFound(pathsRoot, "a", []string{"default"}); err != nil || !reflect.DeepEqual(result.Refusal, want) {
			t.Fatalf("the stop of a = %+v, %v; want %+v and no error", result.Refusal, err, want)
		}
		if got := storedPlanAt(t, pool, pathsRoot, 2); got != nil {
			t.Fatalf("the plan of %s at generation 2 after the refused stop = %+v, want none: the stop changed nothing", pathsRoot, got)
		}
		if got := issue(t, pool, pathsRoot); got.Phase != phase.Admitted || got.Hold != nil {
			t.Fatalf("%s after the refused stop stands in %s (hold %+v), want admitted with no hold", pathsRoot, got.Phase, got.Hold)
		}
	})
	t.Run("a stop of default, the task of the default steps the first step walks, stops it", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmitPathsRoot(t, pool, admission)

		result, err := stop(t, pool, admission, "default")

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
