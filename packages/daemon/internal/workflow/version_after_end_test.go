package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// changeWithA stands the rig's root as ClassifyB's test found it, up to the end of the change: a next
// change of the closed issue opens, and the owner gives it a plan of one task a (implementer,
// reviewer), which merges; a stands in implementing.
func changeWithA(t *testing.T) (*waitRig, int64) {
	t.Helper()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	changeInImplementing(t, rig)
	return rig, defect
}

// endedChangeRig is changeWithA, then the change's end with no pull request of its own: its last
// reported defect is withdrawn and a fresh read of the checks passes (endChange), so a is done where it
// stood, its passed head empty, and the issue stands in verifying with no change open, at
// changeGeneration.
func endedChangeRig(t *testing.T) *waitRig {
	t.Helper()
	rig, defect := changeWithA(t)
	rig.ranOut(waitRoot, "close_read")
	rig.readOfAnotherMerge()
	rig.withdraw(waitRoot, defect, "same as the merged fix")
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) == 1 && !reads[0].nextAt.After(rig.now) {
		rig.ranOut(waitRoot, "close_read")
		rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	}
	ended := rig.issue(waitRoot)
	a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]
	if ended.Phase != phase.Verifying || ended.NextChange != 0 || ended.Generation != changeGeneration || a.State != record.TaskDone ||
		a.PassedHead != "" {
		t.Fatalf("the change did not end as endChange ends it: %s in %s at generation %d with change %d open, a %s at passed head %q",
			waitRoot, ended.Phase, ended.Generation, ended.NextChange, a.State, a.PassedHead)
	}
	return rig
}

// versionTwo is the owner's version 2 over the change's plan, given at generation: it keeps a and adds
// x, which needs a (x is the version's new sink).
func versionTwo(t *testing.T, generation uint64) intake.PlanGiven {
	t.Helper()
	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	return ownersPlan(t, waitRoot, generation, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x)
}

// planAt is the plan of the rig's root at generation as the store holds it now.
func planAt(t *testing.T, rig *waitRig, generation uint64) *record.StoredPlan {
	t.Helper()
	return planOf(t, rig, waitRoot, generation)
}

// planOf is the plan of key at generation as the store holds it now.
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

// joinsAndStartsOf is the queued joins (task_branch rows) of task of the rig's root, and its count of worker
// starts.
func joinsAndStartsOf(t *testing.T, rig *waitRig, task string) ([]record.TaskBranch, int) {
	t.Helper()
	return joinsAndStartsOn(t, rig, waitRoot, task)
}

// joinsAndStartsOn is the queued joins (task_branch rows) of task of key, and its count of worker
// starts.
func joinsAndStartsOn(t *testing.T, rig *waitRig, key, task string) ([]record.TaskBranch, int) {
	t.Helper()
	var joins []record.TaskBranch
	for _, row := range issueOutboxOf(t, rig.pool, key, string(record.OutboxKindTaskBranch)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		if join := payload.(record.TaskBranch); join.Task == task {
			joins = append(joins, join)
		}
	}
	starts := 0
	for _, start := range superviseRowsOf(t, rig.pool, key, "start") {
		if start.PlanTask == task {
			starts++
		}
	}
	return joins, starts
}

// A version after a next change ended with no pull request starts one next change of the issue, and
// its added task runs inside it, joined only to what its needs merged (LEGION's ruling of 2026-12-19,
// rule (1) and its change boundary, INFRA-3570). The ended change left the issue in verifying at
// changeGeneration, a done at an empty passed head; the owner's version 2 keeps a and adds x, which
// needs a. The version is taken; one next change starts at changeGeneration+1, at admitted with the
// status todo; the plan goes on there with its run state, a done and marked carried unmerged, x waiting
// at no act; nothing of x starts at the generation that ended. The change's gate opens on a run that
// attests, as production's runs do: x starts at its first step and waits for its join, queued at the
// change's generation, and that join is ready with no input, a's empty head being no join input: x
// joins the base. The same version given again at the change's generation writes nothing.
//
// The fault it catches is today's take (ProgressProof's FactNext, section D; ClassifyB's test on
// origin/infra-6532/classify-version-after-end 1b780a5b): the version starts x at the old generation,
// the issue moved to implementing, and x's join reads a at an empty head, so under task attestation it
// is never ready.
func TestAVersionAfterANextChangeEndedStartsOneNextChange(t *testing.T) {
	t.Parallel()
	rig := endedChangeRig(t)
	next := uint64(changeGeneration + 1)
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
	if changed.Generation != next || changed.Phase != phase.Admitted || changed.Status != "todo" || changed.NextChange != next ||
		changed.NextChanges != 2 {
		t.Fatalf("version 2 started no next change: %s in %s with status %s at generation %d, change %d open, %d changes; want one change at %d, admitted, todo",
			waitRoot, changed.Phase, changed.Status, changed.Generation, changed.NextChange, changed.NextChanges, next)
	}
	if oldX.State != record.TaskWaiting || len(joins) > 0 || starts > 0 {
		t.Fatalf("x started at the generation that ended: %s at %+v, %d joins, %d starts", oldX.State, oldX.Place, len(joins), starts)
	}
	carried := planAt(t, rig, next)
	a, _ := carried.TaskOf("a")
	x, _ := carried.TaskOf("x")
	if a.State != record.TaskDone || a.PassedHead != "" || x.State != record.TaskWaiting {
		t.Fatalf("the change's plan holds a %s at head %q and x %s, want a done as the ended change left it and x waiting",
			a.State, a.PassedHead, x.State)
	}

	execSQL(t, rig.pool, "alter table run_retros alter column task_attestations set default true")
	firstStepRaw(t, rig.pool, rig.engine, waitRoot)
	gated := planAt(t, rig, next)
	x, _ = gated.TaskOf("x")
	inputs, ready := gated.JoinInputs("x")
	joins, starts = joinsAndStartsOf(t, rig, "x")
	t.Logf("after the change's gate: attests %t; x %s at %+v waiting %q, attempt %d; JoinInputs(x) = %v ready %t; joins of x %+v",
		gated.TaskAttestations, x.State, x.Place, x.StepWait, x.JoinAttempt, inputs, ready, joins)
	if !gated.TaskAttestations || x.State != record.TaskRunning || x.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) ||
		x.StepWait != record.StepWaitJoin || len(joins) != 1 || joins[0].Generation != next {
		t.Fatalf("the change's gate did not start x at its first step waiting for its join at generation %d: attests %t, x %s at %+v waiting %q, joins %+v",
			next, gated.TaskAttestations, x.State, x.Place, x.StepWait, joins)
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

// The controls of TestAVersionAfterANextChangeEndedStartsOneNextChange, each as before LEGION's
// ruling: the version in force given again over the ended change writes nothing and starts no change
// (rule (2)); a version given while the change stands at implementing is taken and started as before,
// in the change's own generation: the change's plan is a (implementer, reviewer), running, and m, which
// needs a and merges; version 2 adds x, which m needs and which needs nothing, and x starts at its
// first step at once, no change opened; and a version over the ended issue moved out of the workflow
// (its status backlog) is taken and starts nothing, x waiting at no act and no change opened (rule (3)),
// where today x starts at its first step.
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
		mergedRoot(t, rig)
		rig.seedDefect(waitRoot, "The page is blank after a save.")
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.started(waitRoot, changeGeneration, 1)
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

// keptVersionRig stands a child in verifying whose tree is not live with its version's request kept:
// the child merged, its plan's task a done, while its root stands at done with its tree closed: not
// live, and not lingering, which would refuse the version (versionRefusal). The owner's version 2
// keeps a and adds x, which needs nothing. The version is taken, the request kept, carried by no
// change, and nothing starts: the child stays in verifying at waitGeneration with x waiting. It
// answers the rig and the root's record.
func keptVersionRig(t *testing.T) (*waitRig, record.Issue) {
	t.Helper()
	rig := newWaitRig(t, "")
	root := record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, rig.pool, root)
	rig.seedChild(waitChild, phase.Merging, "retro")
	approvedGate(t, rig, waitChild)
	rig.mergeChild()
	if child := rig.issue(waitChild); child.Phase != phase.Verifying {
		t.Fatalf("%s after its merge stands in %s, want verifying", waitChild, child.Phase)
	}
	v := record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: rig.now}
	a := record.PlanTask{Issue: waitChild, Generation: waitGeneration, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.", State: record.TaskDone,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	steps := []record.PlanStep{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	// The child ran the owner's version 1 (the rig seeds its run with the default plan, which this
	// replaces): its one task a done.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := record.NewStore().DeletePlan(t.Context(), tx, waitChild, waitGeneration); err != nil {
			return err
		}
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{a}, steps)
	})
	x := givenTask(t, "Do x.", "implementer")
	x.ID = "x"
	result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	kept := rig.issue(waitChild)
	requests := rig.requests(waitChild)
	waiting, _ := planOf(t, rig, waitChild, waitGeneration).TaskOf("x")
	t.Logf("after the version: refusal %+v; %s in %s at generation %d, change %d; requests %+v; x %s",
		result.Refusal, waitChild, kept.Phase, kept.Generation, kept.NextChange, requests, waiting.State)
	if result.Refusal != nil || kept.Phase != phase.Verifying || kept.Generation != waitGeneration || kept.NextChange != 0 ||
		len(requests) != 1 || requests[0].carriedBy != 0 || waiting.State != record.TaskWaiting {
		t.Fatalf("version 2 over %s in a tree that is not live = %+v, %s at generation %d with change %d, requests %+v, x %s; want it taken, the request kept and nothing started",
			waitChild, result.Refusal, kept.Phase, kept.Generation, kept.NextChange, requests, waiting.State)
	}
	return rig, root
}

// judgeStartsKept runs the root again and reads the child's checks past the merger's hour: the read
// reaches the judge of the child's close (judgeClose), whose start of the change (startChangeIfDue)
// the kept request is the reason of. It fails unless one change of the child opened at
// waitGeneration+1, and answers that change's plan.
func judgeStartsKept(t *testing.T, rig *waitRig, root record.Issue) *record.StoredPlan {
	t.Helper()
	root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Implementing, "in_progress", "in_progress", nil
	seedIssue(t, rig.pool, root)
	rig.now = waitMergedAt.Add(2 * time.Hour)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	changed := rig.issue(waitChild)
	t.Logf("after the judge: %s in %s at generation %d, change %d", waitChild, changed.Phase, changed.Generation, changed.NextChange)
	if changed.Generation != waitGeneration+1 || changed.NextChange != waitGeneration+1 {
		t.Fatalf("the judge's start of %s left generation %d with change %d; want one change at %d", waitChild, changed.Generation, changed.NextChange,
			waitGeneration+1)
	}
	return planOf(t, rig, waitChild, waitGeneration+1)
}

// A version over a child in verifying whose tree is not live keeps its request, and the judge of the
// close, once the tree runs, starts the child's next change carrying the plan in force, so the task
// the version added runs in it (LEGION's ruling (A) of 2026-12-19, INFRA-3570). The kept state is
// keptVersionRig's. The root then runs again, and the judge's start (startChangeIfDue), past the
// merger's hour, starts one change at waitGeneration+1 whose plan holds a, done, and x, waiting; the
// change's gate starts x at its first step.
//
// The fault it catches is a judge's start that carries no plan, under which the change holds no x
// and x never runs.
func TestAKeptVersionRequestStartsItsChangeWithThePlan(t *testing.T) {
	t.Parallel()
	rig, root := keptVersionRig(t)
	carried := judgeStartsKept(t, rig, root)
	gotA, _ := carried.TaskOf("a")
	gotX, okX := carried.TaskOf("x")
	if gotA.State != record.TaskDone || !okX || gotX.State != record.TaskWaiting {
		t.Fatalf("the change's plan holds a %s and x %s (held %t), want the plan in force carried: a done, x waiting", gotA.State, gotX.State, okX)
	}
	firstStepRaw(t, rig.pool, rig.engine, waitChild)
	gotX, _ = planOf(t, rig, waitChild, waitGeneration+1).TaskOf("x")
	t.Logf("after the change's gate: x %s at %+v", gotX.State, gotX.Place)
	if gotX.State != record.TaskRunning || gotX.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("x after the change's gate is %s at %+v, want it running at its first step", gotX.State, gotX.Place)
	}
}

// A later version over a kept request is written and starts nothing, and the change the judge opens
// carries the plan then in force (LEGION's ruling of 2026-12-19 09:17:15Z, INFRA-3570, on
// ProgressProof's FactNext). In keptVersionRig's state the owner's version 3 changes only x's text
// and adds no task. It is taken; x still waits at waitGeneration, with no join and no start of it,
// and the child stays in verifying. The judge then opens the change, whose plan holds x waiting with
// version 3's text.
//
// The fault it catches is the later version's start of x (afterVersion's startReady): x runs at the
// generation that ended while the issue stands in verifying, and its join reads a done need at an
// empty head, which never answers.
func TestALaterVersionOverAKeptRequestStartsNothing(t *testing.T) {
	t.Parallel()
	rig, root := keptVersionRig(t)
	x := givenTask(t, "Do x well.", "implementer")
	x.ID = "x"
	result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 3, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	after := rig.issue(waitChild)
	got, _ := planOf(t, rig, waitChild, waitGeneration).TaskOf("x")
	joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
	t.Logf("after version 3: refusal %+v; %s in %s at generation %d, change %d; x %s at %+v with text %q; joins %d, starts %d",
		result.Refusal, waitChild, after.Phase, after.Generation, after.NextChange, got.State, got.Place, got.BlockText, len(joins), starts)
	if result.Refusal != nil || after.Phase != phase.Verifying || after.Generation != waitGeneration || after.NextChange != 0 ||
		got.State != record.TaskWaiting || got.BlockText != "Do x well." || len(joins) > 0 || starts > 0 {
		t.Fatalf("version 3 over the kept request = %+v, %s at generation %d with change %d, x %s with text %q, %d joins, %d starts; want it taken, x waiting with its new text and nothing started",
			result.Refusal, after.Phase, after.Generation, after.NextChange, got.State, got.BlockText, len(joins), starts)
	}
	carriedX, ok := judgeStartsKept(t, rig, root).TaskOf("x")
	if !ok || carriedX.State != record.TaskWaiting || carriedX.BlockText != "Do x well." {
		t.Fatalf("the change's plan holds x %s with text %q (held %t), want x waiting with version 3's text", carriedX.State, carriedX.BlockText, ok)
	}
}

// The control of TestALaterVersionOverAKeptRequestStartsNothing: a later version with no kept request
// starts its ready task as today. The root's next change runs at implementing the owner's version 1:
// a (implementer, reviewer), running, and m, which needs a and merges. Version 2 adds x, which needs a
// and which m needs, so x waits for a. Version 3 adds no task and drops x's need: x is ready, and the
// version starts it at its first step in the change's own generation.
func TestALaterVersionAtWorkStartsAsToday(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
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

// A version that changes only the text of a task waiting at no act in an issue in verifying, where
// no version request is kept, is taken and starts nothing (LEGION's ruling of 2026-12-19 09:17:15Z;
// INFRA-6532's ProgressProof, EngineWrite.engineMove's premise that no task starts while the change
// verifies). The child stands in verifying after its merge, its tree running; its plan holds a, done
// at its review, and x, which needs a and waits at no act, so its needs are done; no request is
// kept. The owner's version 2 changes only x's text: it is taken, the child stays in verifying, and
// x still waits at no act with its new text, no start and no join of it queued.
//
// The fault it catches is afterVersion's start of x (startReady) in verifying where no request is
// kept: x starts at its first step at the generation that ended, and its join is asked. The control
// is TestALaterVersionAtWorkStartsAsToday: at work the same kind of version starts its ready task.
func TestATextOnlyVersionInVerifyingStartsNoWaitingTask(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	approvedGate(t, rig, waitChild)
	rig.mergeChild()
	if child := rig.issue(waitChild); child.Phase != phase.Verifying {
		t.Fatalf("setup: %s after its merge stands in %s, want verifying", waitChild, child.Phase)
	}
	v := record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: rig.now}
	tasks := []record.PlanTask{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.", State: record.TaskDone,
			Place: stepPlace(2)},
		{Issue: waitChild, Generation: waitGeneration, Task: "x", PlanVersion: 1, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		{Issue: waitChild, Generation: waitGeneration, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
	}
	// The child ran the owner's version 1 (the rig seeds its run with the default plan, which this
	// replaces): a done, x waiting at no act.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := record.NewStore().DeletePlan(t.Context(), tx, waitChild, waitGeneration); err != nil {
			return err
		}
		return record.NewStore().PutPlan(t.Context(), tx, v, tasks, steps)
	})
	x := givenTask(t, "Do x well.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	after := rig.issue(waitChild)
	got, _ := planOf(t, rig, waitChild, waitGeneration).TaskOf("x")
	joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
	requests := rig.requests(waitChild)
	t.Logf("after version 2: refusal %+v; %s in %s at generation %d, change %d; requests %+v; x %s at %+v with text %q; joins %d, starts %d",
		result.Refusal, waitChild, after.Phase, after.Generation, after.NextChange, requests, got.State, got.Place, got.BlockText, len(joins), starts)
	if result.Refusal != nil || after.Phase != phase.Verifying || after.Generation != waitGeneration || len(requests) != 0 ||
		got.State != record.TaskWaiting || got.Place.Started() || got.BlockText != "Do x well." || len(joins) > 0 || starts > 0 {
		t.Fatalf("version 2 in verifying = %+v, %s at generation %d, requests %+v, x %s at %+v with text %q, %d joins, %d starts; want it taken, no request kept, x waiting at no act with its new text and nothing started",
			result.Refusal, after.Phase, after.Generation, requests, got.State, got.Place, got.BlockText, len(joins), starts)
	}
}

// A tester the version adds attests what it joined (LEGION's ruling (B) of 2026-12-19, INFRA-3570):
// t, a review step needing a, where a was carried from the ended change done at an empty head and
// marked carried unmerged, attests nothing of a, and its coverage passes with no evidence. The
// control: a tester needing a merged implementer, a at h1 and not marked, still attests a, and its
// coverage waits for a's evidence.
//
// The fault it catches is attested inputs that list the carried need, under which t waits for a pass
// on a's empty head that no evidence can give.
func TestATesterAVersionAddsAttestsWhatItJoined(t *testing.T) {
	t.Parallel()
	planWith := func(a record.PlanTask) *record.StoredPlan {
		return &record.StoredPlan{TaskAttestations: true,
			Tasks: []record.PlanTask{a, {Task: "t", Needs: []string{"a"}, State: record.TaskRunning}},
			Steps: map[string][]record.PlanStep{
				"a": {{Task: "a", Position: 1, Role: "implementer", Type: "implementation"}, {Task: "a", Position: 2, Role: "reviewer", Type: "review"}},
				"t": {{Task: "t", Position: 1, Role: "reviewer", Type: "review"}},
			}}
	}
	carried := planWith(record.PlanTask{Task: "a", State: record.TaskDone, EndedUnmerged: true})
	if got := carried.AttestedInputs("t", 1); len(got) != 0 || !attesterCovered(carried, "t", nil) {
		t.Fatalf("the tester over a carried unmerged a attests %v and is covered %t, want nothing attested and covered", got, attesterCovered(carried, "t", nil))
	}
	merged := planWith(record.PlanTask{Task: "a", State: record.TaskDone, PassedHead: "h1"})
	if got := merged.AttestedInputs("t", 1); len(got) != 1 || got[0] != "a" || attesterCovered(merged, "t", nil) {
		t.Fatalf("the tester over a merged a attests %v and is covered %t, want a attested and not covered with no evidence", got, attesterCovered(merged, "t", nil))
	}
}
