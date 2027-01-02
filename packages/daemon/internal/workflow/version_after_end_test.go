package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedAdmittedVersionChange(t *testing.T, rig *waitRig) {
	t.Helper()
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Tree: waitRoot, Project: "LEGION", Repo: waitRepo, GitHubRepo: waitRepo,
		DefaultBranch: "main", Title: "root", Rank: "U", Status: "todo", DispatchStatus: "todo", LastDispatchSeq: 1,
		Generation: changeGeneration, NextChange: changeGeneration, NextChanges: 1}, phase.Admitted)
	seedTreeLifecycle(t, rig.pool, waitRoot)
	approvedGate(t, rig, waitRoot)
}

func endedChangeRig(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	seedAdmittedVersionChange(t, rig)
	seedEndedChangePlan(t, rig, waitRoot)
	return rig
}

func seedEndedChangePlan(t *testing.T, rig *waitRig, key string) {
	t.Helper()
	mustTake(t, "the change's plan", rig.fact(ownersPlan(t, key, changeGeneration, 1, givenTask(t, "Fix the widget.", "implementer", "reviewer"))))
	issue := rig.issue(key)
	issue.NextChange, issue.Status, issue.DispatchStatus = 0, "testing", "testing"
	issue.OwnState, issue.Phase = record.IssueVerifying, phase.Verifying
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		task := storedTaskID(t, tx, records, key, changeGeneration, "a")
		if err := records.MoveTask(ctx, tx, task, stepPlace(2), record.TaskDone); err != nil {
			return err
		}
		if err := records.MarkVerifyingOver(ctx, tx, key, changeGeneration, "a"); err != nil {
			return err
		}
		if err := standsAsSeeded(ctx, tx, issue); err != nil {
			return err
		}
		return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
	})
	rig.stands(key, phase.Verifying, "testing")
	if got := tasksOf(t, rig.pool, rig.engine, key)["a"]; got.State != record.TaskDone || got.PassedHead != "" {
		t.Fatalf("%s's ended change holds a %s at passed head %q, want done with no head", key, got.State, got.PassedHead)
	}
}

func advanceVersionFixture(t *testing.T, rig *waitRig, key string) uint64 {
	t.Helper()
	before := rig.issue(key)
	after := before
	after.Generation++
	after.NextChange, after.NextChanges = after.Generation, before.NextChanges+1
	after.Phase, after.OwnState, after.Status, after.DispatchStatus = phase.Admitted, record.IssueAdmitted, "todo", "todo"
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		carry, err := rig.engine.pendingVersion(ctx, tx, before)
		if err != nil {
			return err
		}
		if carry == nil {
			t.Fatal("the verifying issue holds no plan waiting to carry")
		}
		if err := rig.engine.WriteIssue(ctx, tx, after); err != nil {
			return err
		}
		return rig.engine.carryVersion(ctx, tx, key, carry, &after)
	})
	return after.Generation
}

func versionTwo(t *testing.T, generation uint64) intake.PlanGiven {
	t.Helper()
	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	return ownersPlan(t, waitRoot, generation, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x)
}

func planAt(t *testing.T, rig *waitRig, generation uint64) *record.StoredPlan {
	t.Helper()
	return planOf(t, rig, waitRoot, generation)
}

func planOf(t *testing.T, rig *waitRig, key string, generation uint64) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(context.Background(), tx, key, generation)
		return err
	})
	if stored == nil {
		t.Fatalf("%s holds no plan at generation %d", key, generation)
	}
	return stored
}

func joinsAndStartsOf(t *testing.T, rig *waitRig, task string) ([]int, int) {
	t.Helper()
	return joinsAndStartsOn(t, rig, waitRoot, task)
}

func joinsAndStartsOn(t *testing.T, rig *waitRig, key, task string) ([]int, int) {
	t.Helper()
	starts := 0
	for _, start := range superviseRowsOf(t, rig.pool, key, "start") {
		if start.PlanTask == task {
			starts++
		}
	}
	return joinRowAttempts(t, rig.pool, key, task), starts
}

func TestAVersionWrittenWhileVerifyingCarriesTheEndedChangesPlan(t *testing.T) {
	t.Parallel()
	rig := endedChangeRig(t)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitRoot, changeGeneration, waitRoot, rig.now, true)
	})
	execSQL(t, rig.pool, "update run_retros set task_attestations = true where issue = $1 and generation = $2", waitRoot, int64(changeGeneration))
	assertAttestationRun(t, rig.pool, waitRoot, changeGeneration)
	result := rig.fact(versionTwo(t, changeGeneration))
	changed := rig.issue(waitRoot)
	joins, starts := joinsAndStartsOf(t, rig, "x")
	old := planAt(t, rig, changeGeneration)
	oldX, _ := old.TaskOf("x")
	t.Logf("after the version: refusal %+v; %s in %s with status %s at generation %d, change %d open, %d changes; x at the old generation %s at %+v; joins of x %d, starts of x %d",
		result.Refusal, waitRoot, changed.Phase, changed.Status, changed.Generation, changed.NextChange, changed.NextChanges, oldX.State, oldX.Place,
		len(joins), starts)
	if result.Refusal != nil {
		t.Fatalf("version 2 over the ended change was refused: %+v", result.Refusal)
	}
	if changed.Generation != changeGeneration || changed.Phase != phase.Verifying || changed.NextChange != 0 {
		t.Fatalf("version 2 left %s in %s at generation %d with change %d, want verifying at generation %d with no open change",
			waitRoot, changed.Phase, changed.Generation, changed.NextChange, changeGeneration)
	}
	if oldX.State != record.TaskWaiting || len(joins) > 0 || starts > 0 {
		t.Fatalf("x started at the generation that ended: %s at %+v, %d joins, %d starts", oldX.State, oldX.Place, len(joins), starts)
	}
	next := advanceVersionFixture(t, rig, waitRoot)
	carried := planAt(t, rig, next)
	a, _ := carried.TaskOf("a")
	x, _ := carried.TaskOf("x")
	if a.State != record.TaskDone || a.PassedHead != "" || !a.CarriedUnmerged() || x.State != record.TaskWaiting {
		t.Fatalf("the change's plan holds a %s at head %q (carried unmerged %t) and x %s, want a carried unmerged and x waiting",
			a.State, a.PassedHead, a.CarriedUnmerged(), x.State)
	}

	firstStepRaw(t, rig.pool, rig.engine, waitRoot)
	gated := planAt(t, rig, next)
	x, _ = gated.TaskOf("x")
	inputs, ready := gated.JoinInputs("x")
	joins, _ = joinsAndStartsOf(t, rig, "x")
	if !gated.TaskAttestations {
		t.Errorf("the started generation %d did not carry the ended run's task-attestation rule", next)
	}
	if x.State != record.TaskRunning || x.Place != stepPlace(1) || x.StepWait == record.StepWaitJoin || len(joins) != 0 {
		t.Errorf("the change's gate left x %s at %+v waiting %q with legacy preparation rows %v, want it running at its first step without a join wait",
			x.State, x.Place, x.StepWait, joins)
	}
	if !ready || len(inputs) != 0 {
		t.Fatalf("x's join reads %v (ready %t), want it ready with no input: a's empty head from the ended change is no join input", inputs, ready)
	}

	rows := planRowsOf(t, rig.pool, waitRoot)
	again := rig.fact(versionTwo(t, next))
	if got := rig.issue(waitRoot); again.Refusal != nil || got.Generation != next || got.NextChanges != 2 || planRowsOf(t, rig.pool, waitRoot) != rows {
		t.Fatalf("version 2 given again at the change's generation = %+v, generation %d, %d changes, plan rows %v; want it taken with nothing written (%v)",
			again.Refusal, got.Generation, got.NextChanges, planRowsOf(t, rig.pool, waitRoot), rows)
	}
}

// A repeated plan, a plan in a running change, and a plan out of the workflow.
func TestAVersionAfterANextChangeEndedControls(t *testing.T) {
	t.Parallel()
	t.Run("an identical version writes nothing", func(t *testing.T) {
		t.Parallel()
		rig := endedChangeRig(t)
		rows := planRowsOf(t, rig.pool, waitRoot)
		result := rig.fact(ownersPlan(t, waitRoot, changeGeneration, 1, givenTask(t, "Fix the widget.", "implementer", "reviewer")))
		after := rig.issue(waitRoot)
		if result.Refusal != nil || after.Generation != changeGeneration || after.Phase != phase.Verifying || after.NextChange != 0 ||
			planRowsOf(t, rig.pool, waitRoot) != rows {
			t.Fatalf("version 1 given again = %+v, %s in %s at generation %d with change %d, plan rows %v; want it taken with nothing written (%v)",
				result.Refusal, waitRoot, after.Phase, after.Generation, after.NextChange, planRowsOf(t, rig.pool, waitRoot), rows)
		}
	})
	t.Run("a version at implementing is taken and started as before", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		seedAdmittedVersionChange(t, rig)
		a := givenTask(t, "Fix the widget.", "implementer", "reviewer")
		m := givenTask(t, "Merge the fix.", "implementer")
		m.ID, m.Needs = "m", []string{"a"}
		mustTake(t, "the change's plan", rig.fact(ownersPlan(t, waitRoot, changeGeneration, 1, a, m)))
		firstStep(t, rig.pool, rig.engine, waitRoot)
		x := givenTask(t, "Do x.", "implementer")
		x.ID = "x"
		m.Needs = []string{"a", "x"}
		result := rig.fact(ownersPlan(t, waitRoot, changeGeneration, 2, a, m, x))
		after := rig.issue(waitRoot)
		got := tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]
		t.Logf("after version 2 at implementing: refusal %+v; %s in %s at generation %d with change %d; x %s at %+v",
			result.Refusal, waitRoot, after.Phase, after.Generation, after.NextChange, got.State, got.Place)
		if result.Refusal != nil || after.Generation != changeGeneration || after.Phase != phase.Implementing || after.NextChange != changeGeneration ||
			got.State != record.TaskRunning || got.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
			t.Fatalf("version 2 at implementing = %+v, %s in %s at generation %d with change %d; x %s at %+v; want it taken and x started at its first step",
				result.Refusal, waitRoot, after.Phase, after.Generation, after.NextChange, got.State, got.Place)
		}
	})
	t.Run("a version out of the workflow starts nothing", func(t *testing.T) {
		t.Parallel()
		rig := endedChangeRig(t)
		execSQL(t, rig.pool, "update issues set status = 'backlog' where key = $1", waitRoot)
		result := rig.fact(versionTwo(t, changeGeneration))
		after := rig.issue(waitRoot)
		x := tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]
		joins, starts := joinsAndStartsOf(t, rig, "x")
		t.Logf("after the version out of the workflow: refusal %+v; %s in %s with status %s at generation %d, change %d; x %s at %+v, %d joins, %d starts",
			result.Refusal, waitRoot, after.Phase, after.Status, after.Generation, after.NextChange, x.State, x.Place, len(joins), starts)
		if result.Refusal != nil || after.Generation != changeGeneration || after.NextChange != 0 || x.State != record.TaskWaiting ||
			len(joins) > 0 || starts > 0 {
			t.Fatalf("version 2 out of the workflow = %+v, generation %d, change %d; x %s, %d joins, %d starts; want it taken and nothing started",
				result.Refusal, after.Generation, after.NextChange, x.State, len(joins), starts)
		}
	})
}

func versionWaitingOnVerification(t *testing.T) *waitRig {
	t.Helper()
	rig := readyChild(t, phase.Verifying)
	closeTree(t, rig)
	result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 2,
		givenTask(t, "Fix the widget.", "implementer", "reviewer"), xNeedingA(t, "Do x again.")))
	mustTake(t, "the version while the tree is closed", result)
	return rig
}

func TestAPlanWrittenWhileVerifyingCarriesToTheNextGeneration(t *testing.T) {
	t.Parallel()
	rig := versionWaitingOnVerification(t)
	rig.seedRoot(phase.Implementing, "in_progress")
	next := advanceVersionFixture(t, rig, waitChild)
	carried := planOf(t, rig, waitChild, next)
	gotA, _ := carried.TaskOf("a")
	gotX, okX := carried.TaskOf("x")
	if gotA.State != record.TaskDone || !okX || gotX.State != record.TaskWaiting {
		t.Fatalf("the change's plan holds a %s and x %s (held %t), want the plan in force carried: a done, x waiting", gotA.State, gotX.State, okX)
	}
	firstStepRaw(t, rig.pool, rig.engine, waitChild)
	gotX, _ = planOf(t, rig, waitChild, next).TaskOf("x")
	t.Logf("after the change's gate: x %s at %+v", gotX.State, gotX.Place)
	if gotX.State != record.TaskRunning || gotX.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("x after the change's gate is %s at %+v, want it running at its first step", gotX.State, gotX.Place)
	}
}

// A later version keeps its task waiting for verification and carries the latest text.
func TestALaterVersionWhileVerifyingCarriesItsTextWithoutStarting(t *testing.T) {
	t.Parallel()
	rig := versionWaitingOnVerification(t)
	x := givenTask(t, "Do x well.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 3, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	after := rig.issue(waitChild)
	got, _ := planOf(t, rig, waitChild, waitGeneration).TaskOf("x")
	joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
	t.Logf("after version 3: refusal %+v; %s in %s at generation %d, change %d; x %s at %+v with text %q; joins %d, starts %d",
		result.Refusal, waitChild, after.Phase, after.Generation, after.NextChange, got.State, got.Place, got.BlockText, len(joins), starts)
	if result.Refusal != nil || after.Phase != phase.Verifying || after.Generation != waitGeneration || after.NextChange != 0 ||
		got.State != record.TaskWaiting || got.BlockText != "Do x well." || len(joins) > 0 || starts > 0 {
		t.Fatalf("version 3 while verifying = %+v, %s at generation %d with change %d, x %s with text %q, %d joins, %d starts; want it taken, x waiting with its new text and nothing started",
			result.Refusal, after.Phase, after.Generation, after.NextChange, got.State, got.BlockText, len(joins), starts)
	}
	rig.seedRoot(phase.Implementing, "in_progress")
	next := advanceVersionFixture(t, rig, waitChild)
	carriedX, ok := planOf(t, rig, waitChild, next).TaskOf("x")
	if !ok || carriedX.State != record.TaskWaiting || carriedX.BlockText != "Do x well." {
		t.Fatalf("the change's plan holds x %s with text %q (held %t), want x waiting with version 3's text", carriedX.State, carriedX.BlockText, ok)
	}
}

// A later version can start a task that becomes ready in a running change.
func TestALaterVersionAtWorkStartsAsToday(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	seedAdmittedVersionChange(t, rig)
	a := givenTask(t, "Fix the widget.", "implementer", "reviewer")
	m := givenTask(t, "Merge the fix.", "implementer")
	m.ID, m.Needs = "m", []string{"a"}
	mustTake(t, "the change's plan", rig.fact(ownersPlan(t, waitRoot, changeGeneration, 1, a, m)))
	firstStep(t, rig.pool, rig.engine, waitRoot)
	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	m.Needs = []string{"a", "x"}
	mustTake(t, "version 2", rig.fact(ownersPlan(t, waitRoot, changeGeneration, 2, a, m, x)))
	if waiting := tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]; waiting.State != record.TaskWaiting {
		t.Fatalf("x after version 2 is %s, want it waiting for a", waiting.State)
	}
	x.Needs = nil
	result := rig.fact(ownersPlan(t, waitRoot, changeGeneration, 3, a, m, x))
	after := rig.issue(waitRoot)
	got := tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]
	t.Logf("after version 3 at implementing: refusal %+v; %s in %s at generation %d; x %s at %+v", result.Refusal, waitRoot, after.Phase, after.Generation,
		got.State, got.Place)
	if result.Refusal != nil || after.Generation != changeGeneration || got.State != record.TaskRunning ||
		got.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("version 3 at implementing = %+v, generation %d, x %s at %+v; want it taken and x started at its first step", result.Refusal,
			after.Generation, got.State, got.Place)
	}
}

func TestAPersonsTodoStartsANewGenerationOfTheChild(t *testing.T) {
	t.Parallel()
	rig := versionWaitingOnVerification(t)
	rig.seedRoot(phase.Implementing, "in_progress")
	before := rig.issue(waitChild)
	mustTake(t, "the person's todo", rig.fact(intake.DispatchIssue{Key: before.Key, Seq: before.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "todo", Title: before.Title, Rank: before.Rank, Parent: waitRoot,
		ResolvedRepo: before.Repo, PersonActor: "a-person", StatusChanged: true}))
	after := rig.issue(waitChild)
	if after.Generation != before.Generation+1 || after.NextChange != 0 || after.Phase != phase.Admitted || after.Status != "todo" {
		t.Fatalf("the todo left %s in %s at generation %d with status %q and open change %d, want a new admission",
			after.Key, after.Phase, after.Generation, after.Status, after.NextChange)
	}
}

func TestAVersionThatChangesAStoppedTaskWhileATaskVerifiesKeepsItStopped(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Verifying, phase.Implementing} {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			rig := readyChild(t, at)
			mustTake(t, "the architect's stop of x", rig.fact(ownersStop(t, rig.issue(waitChild), "x")))
			if stopped := xStartsOf(t, rig); stopped.task.State != record.TaskStopped {
				t.Fatalf("setup: x after the stop is %s, want stopped", stopped.task.State)
			}
			result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), xNeedingA(t, "Do x well.")))
			got := xStartsOf(t, rig)
			t.Logf("after version 2 in %s: refusal %+v; x %s at %+v with text %q; starts %d, joins %d", at, result.Refusal, got.task.State,
				got.task.Place, got.task.BlockText, got.starts, got.joins)
			if result.Refusal != nil || got.task.BlockText != "Do x well." {
				t.Fatalf("UNKNOWN: version 2 = %+v with x's text %q; want it taken and written", result.Refusal, got.task.BlockText)
			}
			if at == phase.Verifying {
				if got.task.State != record.TaskStopped || got.starts != 0 || got.joins != 0 {
					t.Errorf("version 2 while a verifies left x %s at %+v with %d starts and %d joins; want it still stopped, nothing started",
						got.task.State, got.task.Place, got.starts, got.joins)
				}
				return
			}
			if got.task.State != record.TaskRunning || got.task.Place != stepPlace(1) {
				t.Errorf("control: version 2 at work left x %s at %+v; want it restarted at its first step", got.task.State, got.task.Place)
			}
		})
	}
}

func xNeedingA(t *testing.T, text string) plan.Task {
	t.Helper()
	x := givenTask(t, text, "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	return x
}
