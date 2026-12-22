package admit

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
			completeDesign(t, pool, admission, pathsRoot)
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
		tick(t, pool, admission, "prepare-child-architect")
		seedMirrorChild(t, pool, pathsChild, "todo", pathsRoot, blocker)
		seedMirror(t, pool, blocker, "in_progress")
		stopWaitingTask(t, pool, admission, pathsChild)

		applyOwnersCall(t, pool, admission, "plan-v2", ownersVersion(t, pathsChild, 2, "Build the widget, and its manual."))

		assertWaitsForItsFirstStep(t, pool, pathsChild, "while the issue it waits on is open")
		completeDesign(t, pool, admission, pathsChild)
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
		completeDesign(t, pool, admission, pathsRoot)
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

func TestStopAndReleaseKeepsTheFirstPlanSettled(t *testing.T) {
	t.Parallel()
	const formerOwner = "LEGION-210"
	for _, tc := range []struct {
		name     string
		legacy   bool
		giveLate bool
		upgrade  bool
	}{
		{name: "a design report and promotion"},
		{name: "promotion with an upgrade receipt", legacy: true},
		{name: "a generation zero plan after settlement", giveLate: true},
		{name: "upgrade after the released stop", upgrade: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			lingeringRoot(t, pool)
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := t.Context()
				version := record.PlanVersion{Issue: pathsRoot, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
					ArtifactID: pathsArtifact, GivenBy: architectClaim(t, formerOwner), GivenAt: fixedNow}
				tasks := []record.PlanTask{{Issue: pathsRoot, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Keep the existing work.",
					State: record.TaskWaiting, Merges: true}}
				steps := []record.PlanStep{
					{Issue: pathsRoot, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
					{Issue: pathsRoot, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
				}
				if err := record.NewStore().PutPlan(ctx, tx, version, tasks, steps); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `update plan_tasks set branch = $2 where issue = $1 and generation = 1 and task = 'a'`,
					pathsRoot, claim.IssueBranch(pathsRoot)); err != nil {
					t.Fatal(err)
				}
			})
			rcPullRequest(t, pool, pathsRoot, 43)
			confirmNeverMerged(t, pool, pathsRoot)
			moveTodo := func(id string, seq int64) {
				t.Helper()
				apply(t, pool, admission, id, intake.DispatchIssue{Key: pathsRoot, ResolvedRepo: "acme/widgets", Seq: seq,
					Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: handed}, admission.engine)
			}
			moveTodo("readmit", 2)
			if got := issue(t, pool, pathsRoot); got.Generation != 2 || got.Phase != phase.Admitted || got.WorkStart != nil {
				t.Fatalf("after readmission = %s at generation %d with receipt %v, want admitted at generation 2 without a receipt",
					got.Phase, got.Generation, got.WorkStart)
			}
			apply(t, pool, admission, "admitted-status", intake.DispatchIssue{Key: pathsRoot, ResolvedRepo: "acme/widgets", Seq: 3,
				Type: "issue.updated", Status: "in_progress", Title: "root", Rank: "A", HandedOver: handed, DaemonActor: true}, admission.engine)
			if got := issue(t, pool, pathsRoot); got.Status != "in_progress" || got.DispatchStatus != "in_progress" {
				t.Fatalf("before the stop: record status %q, Dispatch status %q; want both in_progress", got.Status, got.DispatchStatus)
			}
			if tc.upgrade {
				seedReleasedFirstPlanStop(t, pool, issue(t, pool, pathsRoot))
			} else {
				applyOwnersCall(t, pool, admission, "stop", intake.TaskStopped{Issue: pathsRoot, Generation: 2, Task: "a", By: architectClaim(t, pathsRoot)})
			}
			if got := issue(t, pool, pathsRoot); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Admitted {
				t.Fatalf("after stop = %s with hold %+v, want held from admitted", got.Phase, got.Hold)
			}
			if got := mnwCount(t, pool, pathsRoot, "notice", "plan-not-taken"); got != 1 {
				t.Fatalf("plan-not-taken notices after the stop = %d, want one", got)
			}
			if tc.upgrade {
				st, err := testpg.OpenStore(t.Context(), pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				if applied, err := st.Migrate(t.Context()); err != nil || applied != 1 {
					t.Fatalf("upgrade after the stop applied %d migrations (%v), want one", applied, err)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					settled, err := record.NewStore().FirstPlanSettled(t.Context(), tx, pathsRoot, 2)
					if err != nil || !settled {
						t.Errorf("the stopped generation was backfilled = %t (%v), want true", settled, err)
					}
				})
			}
			moveTodo("release", 4)
			if got := issue(t, pool, pathsRoot); got.Generation != 2 || got.Phase != phase.Admitted || got.Hold != nil {
				t.Fatalf("after release = %s at generation %d with hold %+v, want admitted at generation 2 without a hold",
					got.Phase, got.Generation, got.Hold)
			}
			if starts := workerStarts(t, pool, pathsRoot); len(starts) != 0 {
				t.Fatalf("worker starts before promotion = %v, want none", starts)
			}
			if tc.giveLate {
				late := ownersVersion(t, pathsRoot, 2, "Keep the existing work and add tests.")
				late.Generation = 0
				result, err := applyRankedFact(t, t.Context(), pool, "api", "late-plan", late, admission.engine, admission)
				if err != nil || result.Refusal == nil || result.Refusal.Code != "PLAN_STALE_GENERATION" {
					t.Fatalf("generation zero plan after settlement = %+v, refusal %+v (%v), want PLAN_STALE_GENERATION", result, result.Refusal, err)
				}
				if stored := storedPlanAt(t, pool, pathsRoot, 0); stored != nil {
					t.Fatalf("the refused generation zero plan wrote %+v", stored.Version)
				}
				return
			}
			if tc.legacy {
				seedLegacyWorkStart(t, pool, pathsRoot)
			} else {
				completeDesignBeforePass(t, pool, admission, pathsRoot)
			}
			applyFact(t, pool, admission, "gate-open", intake.GateRegistered{Issue: pathsRoot, ArtifactID: "root-spec", Version: 1,
				ApprovedVersion: 1, ApprovedMark: record.EventMark{Seq: 5, At: reviewedAt}, ReviewedBy: alice})

			current := storedPlanAt(t, pool, pathsRoot, 2)
			task, ok := current.TaskOf("a")
			if !ok || current.Version.GivenBy != architectClaim(t, formerOwner) || task.State != record.TaskRunning {
				t.Fatalf("plan after promotion = %+v, want the former owner's plan with task a running", current)
			}
			if got, want := workerStarts(t, pool, pathsRoot), []string{"implementer/implementing@2"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("worker starts after promotion = %v, want %v", got, want)
			}
			if got := mnwCount(t, pool, pathsRoot, "notice", "plan-not-taken"); got != 1 {
				t.Fatalf("plan-not-taken notices after stop, release and promotion = %d, want one", got)
			}
		})
	}
}

func seedReleasedFirstPlanStop(t *testing.T, pool *pgxpool.Pool, current record.Issue) {
	t.Helper()
	ctx := t.Context()
	if _, err := pool.Exec(ctx, headerWayBack(t, 20261222132027), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("restore the schema before first plan settlement markers: %v", err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.CarryPlan(ctx, tx, current.Key, 1, current.Generation, false); err != nil {
			t.Fatal(err)
		}
		stored, err := records.Plan(ctx, tx, current.Key, current.Generation)
		if err != nil || stored == nil || len(stored.Tasks) != 1 {
			t.Fatalf("the released stop's selected plan = %+v (%v), want one task", stored, err)
		}
		why := fmt.Sprintf("task a of %s was stopped by its owner", current.Key)
		if err := records.StopTask(ctx, tx, stored.Tasks[0].ID, why); err != nil {
			t.Fatal(err)
		}
		if err := records.PutStanding(ctx, tx, current, record.PhaseCopy{Phase: phase.Held,
			Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}}); err != nil {
			t.Fatal(err)
		}
		if err := records.MarkIssueMoved(ctx, tx, current.Key, fixedNow); err != nil {
			t.Fatal(err)
		}
		if err := records.MarkHoldBegan(ctx, tx, current.Key, fixedNow); err != nil {
			t.Fatal(err)
		}
		owner := architectClaim(t, current.Key)
		removed := intake.TaskWorkRemoved("a", []string{"the branch " + claim.IssueBranch(current.Key), "pull request #43"})
		for _, notice := range []record.Notice{
			{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "Legion did not pass over the earlier owner's plan. " + removed.Reason},
			{Kind: "task-stopped", Role: claim.RoleArchitect, Phase: phase.Admitted, StoppedBy: owner, Reason: why + ", the architect " + string(owner)},
		} {
			row, err := record.NewOutboxRow(current.Key, notice, fixedNow)
			if err != nil {
				t.Fatal(err)
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := records.MarkProcessed(ctx, tx, "api", "api:tasks/stop:LEGACYSTOP"); err != nil {
			t.Fatal(err)
		}
	})
}
