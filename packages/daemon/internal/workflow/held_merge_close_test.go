package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// recordedPullRequestOf is the pull request of task of key as the record reads it whole, nil for
// none.
func recordedPullRequestOf(t *testing.T, pool *pgxpool.Pool, key, task string) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil {
			return err
		}
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, key, issue.Generation, task))
		return err
	})
	return pr
}

// heldChild is the wait rig's tree, in a project that runs no production check, with its child
// LEGION-209 held with its task stopped, holding tasks, and its pull request #43 open
// (heldChildIn).
func heldChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	return heldChildIn(newWaitRig(t, ""), tasks...)
}

// heldChildIn is heldChild on rig: the root stands in implementing, and the root's architect holds
// its claim as session-architect. tasks are given in the order they started, and each task that
// started holds the branch its start gave it: the child's own for the first, which no task stopped
// before its first step held then, and legion/LEGION-209.<id> for each after it. A task that never
// ran holds none. Task a is the plan's task that merges, and #43 is its own pull request: on the
// branch its start gave it, or, where a never ran, on the child's own branch, which a takes at its
// first start where it needs no other task (record.StoredPlan.TaskOfBranch).
func heldChildIn(rig *waitRig, tasks ...planTask) *waitRig {
	t := rig.t
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
		Generation: waitGeneration, Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, rig.pool, waitChild, waitGeneration, tasks...)
	merges, first := claim.IssueBranch(waitChild), true
	for _, task := range tasks {
		if !task.place.Started() {
			continue
		}
		branch := claim.IssueBranch(waitChild)
		if !first {
			branch += "." + task.id
		}
		first = false
		seedTaskBranch(t, rig.pool, waitChild, task.id, branch)
		if task.id == "a" {
			merges = branch
		}
	}
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: merges, Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedArchitectClaim(t, rig.pool, waitRoot)
	return rig
}

// heldMergedChild is heldChild once #43 merged. The merge comes while the child stands held with its
// task stopped, which awaits no merge (awaitsMerge), and takes it where the task stands
// (takeStoppedMerge).
func heldMergedChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	rig := heldChild(t, tasks...)
	rig.mergeChild()
	return rig
}

// heldChildAfterReplan is the wait rig's tree with its child LEGION-209 where the daemon's own facts
// leave a child whose one task ran on its own branch, was stopped, and was then made to need a new
// task: the root stands in implementing, and the root's architect holds its claim as
// session-architect. The owner's version 1 gives the child one task, a, which the child's first step
// starts on the child's own branch (startReady), where #43 opens as a's own pull request. The owner
// stops a, and version 2 makes a need a new task, b: a waits at no act and keeps its branch, which no
// write of a stop, a move or a version clears, and b starts on legion/LEGION-209.b. leaveB then
// leaves b at its step, not done, and the owner stops a where it waits. The child stands held from
// admitted with its task stopped, at in_progress, the status a's start wrote.
func heldChildAfterReplan(t *testing.T, leaveB func(rig *waitRig)) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Admitted, "todo")
	seedArchitectClaim(t, rig.pool, waitRoot)
	a := givenTask(t, "Build the widget.", "implementer", "tester")
	mustTake(t, "version 1", rig.fact(ownersPlan(t, waitChild, waitGeneration, 1, a)))
	firstStep(t, rig.pool, rig.engine, waitChild)
	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitChildNumber, Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo,
		UpdatedAt: rig.now})
	mustTake(t, "the owner's stop of a", rig.fact(ownersStop(t, rig.issue(waitChild), "a")))
	a.Needs = []string{"b"}
	b := givenTask(t, "Build the part.", "implementer", "tester")
	b.ID = "b"
	mustTake(t, "version 2", rig.fact(ownersPlan(t, waitChild, waitGeneration, 2, a, b)))
	leaveB(rig)
	mustTake(t, "the owner's stop of a where it waits", rig.fact(ownersStop(t, rig.issue(waitChild), "a")))
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	if a, b := tasks["a"], tasks["b"]; a.Branch != claim.IssueBranch(waitChild) || b.Branch != claim.IssueBranch(waitChild)+".b" {
		t.Fatalf("after the re-plan a holds %q and b %q, want a on %s and b on its own branch: the fixture's premise", a.Branch, b.Branch,
			claim.IssueBranch(waitChild))
	}
	if pr := recordedPullRequestOf(t, rig.pool, waitChild, "a"); pr == nil || pr.Number != waitChildNumber {
		t.Fatalf("a's own pull request after the re-plan = %+v, want #%d: the fixture's premise", pr, waitChildNumber)
	}
	return rig
}

// mergeInRun is GitHub's merge of #43 at the rig's clock. The child's run started at its first step,
// on that clock, after waitMergedAt, and a merge GitHub made before the run started is no merge of
// that run (madeInRun), so mergeChild's merge at waitMergedAt would leave the child's work unmerged.
func mergeInRun(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, MergedAt: rig.now})
}

// stoppedBeforeItsFirstStep is the child's one task, a, stopped before its first step went out.
var stoppedBeforeItsFirstStep = planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
	state: record.TaskStopped}

// doneBy is session's done on the child in Dispatch, which resolves the child to its own repository.
func doneBy(rig *waitRig, session string) {
	rig.t.Helper()
	rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild,
		Parent: waitRoot, Rank: "V", ActorSession: session})
}

// architectsDone is the root's architect writing done on the child, as its owning architect.
func architectsDone(rig *waitRig) {
	rig.t.Helper()
	doneBy(rig, "session-architect")
}

// setBack is the one close-waits notice told on told: the set-back of a done, told on the issue of
// the architect claim its writer holds, or on the child where its writer holds none.
func setBack(rig *waitRig, told string) record.Notice {
	rig.t.Helper()
	notices := noticesOfKind(rig.t, rig.pool, told, "close-waits")
	if len(notices) != 1 {
		rig.t.Fatalf("close-waits notices on %s = %+v, want the one set-back of the done", told, notices)
	}
	return notices[0]
}

// heldDoneSetBack is what the set-back of a done on a merged child that stays held with its task
// stopped says after naming the done: a status write moves nothing, and its merge stands it in
// verifying once nothing holds that move.
const heldDoneSetBack = " Its pull request merged while it stays held with its task stopped, and a status write moves nothing: the daemon told its architect what holds its merge from standing it in verifying, where its checks close it, or a person closes it."

// stoppedMergeNotice is the pr-merged notice of #43's merge while task a stood stopped at its
// place and the child stayed held for why.
func stoppedMergeNotice(t *testing.T, rig *waitRig, why string) {
	t.Helper()
	notices := noticesOfKind(t, rig.pool, waitChild, "pr-merged")
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, waitChild+" stays held: "+why+".") {
		t.Fatalf("pr-merged notices on %s = %+v, want one that says it stays held: %s", waitChild, notices, why)
	}
}

// The merge of a child held with its task stopped, its own pull request merged in this generation,
// stands the child in verifying at that merge, as a merge in merging does (entryStands): the status
// testing, the merge snapshot of that merge, the stored wait with the entry's moment and the read it
// waits for, one row for close-wait.md, one read of its checks and one close-waits notice of the
// entry. Its one status row is the move's testing over the todo Dispatch shows. The child holds no
// hold, its task is done at its merge, and nobody wrote done.
//
// The fault it catches is a merge that moves a held child nowhere, which leaves it held until an
// actor writes done on merged work (its control: closeMerged without takeStoppedMerge, under which
// the child stays held with its task stopped).
func TestAMergeStandsAChildHeldWithItsTaskStoppedInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	want := []record.StatusWrite{record.OrdinaryStatusWrite("testing", "todo", "")}
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the move's testing over the todo", waitChild, got, want)
	}
	if hold := rig.issue(waitChild).Hold; hold != nil {
		t.Fatalf("%s stands in verifying with the hold %+v, want none", waitChild, hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if got := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(got) != 0 {
		t.Fatalf("pr-merged notices on %s = %+v, want none: its merge moved it", waitChild, got)
	}
}

// The merge of a child held with its task stopped on a next change (record.OnNextChange) stands it
// in verifying at that merge as on any generation, and the take ends the change there, as a next
// change's merge in merging does (changeMerged): the clear that started the change deleted every
// pull request row that was not open, and the change follows no merge of #43 (followedMerge), so
// the merged #43 is the change's own merge. The child stands in verifying as an entry leaves it, at
// its generation with no next change open, the reason the change carried is marked merged, and the
// stored wait says the change ended at #43.
//
// The fault it catches is a held child on a next change that its merge leaves held while the
// change's own merge is recorded (its control: takeStoppedMerge answering that the next change is
// open before it reads the merge, under which the child stays held).
func TestAMergeStandsAStoppedChildOnItsNextChangeInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	seedIssue(t, rig.pool, child)
	var carried int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration - 1,
			Kind: record.DefectKindDefect, Text: "The page is blank after a save.", Role: claim.RoleArchitect, Head: headTwo, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	rig.mergeChild()
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
		t.Fatalf("%s stands at generation %d with change %d open, want %d with none: its merge ended the change", waitChild, got.Generation,
			got.NextChange, waitGeneration)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != carried || rows[0].carriedBy != waitGeneration || !rows[0].merged ||
		rows[0].withdrawn {
		t.Fatalf("the reasons of %s = %+v, want defect %d carried by change %d and merged", waitChild, rows, carried, waitGeneration)
	}
	if ended := rig.stored(waitChild).Ended; ended == nil || ended.Generation != waitGeneration || ended.PullRequest != waitChildNumber {
		t.Fatalf("the stored wait's end = %+v, want change %d ended at #%d", ended, waitGeneration, waitChildNumber)
	}
}

// The merge of a child held with its task stopped on a next change, whose one merged pull request is
// the merge the change follows, leaves the child held: the change follows #43
// (Issue.NextChangeFollows and NextChangeFollowsRepo), whose row the clear that started the change
// deleted and whose opened and merge, delivered again, wrote back (followedMerge), so the change has
// merged no pull request of its own. The change stays open at the child's generation, the reason it
// carries is not marked merged, the stored wait records no end of it, the child stays held with its
// task stopped at no act, and its architect is told why. Its owning architect's done then moves
// nothing: it is set back, and the child stays held.
//
// The predecessor guard keeps the change open. Without it, taking #43 would mark the
// change and its reasons merged, although the change has no merge of its own.
func TestAMergeLeavesAStoppedChildHeldOnANextChangeThatMergedNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	child.NextChangeFollows, child.NextChangeFollowsRepo = waitChildNumber, waitRepo
	seedIssue(t, rig.pool, child)
	var carried int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration - 1,
			Kind: record.DefectKindDefect, Text: "The page is blank after a save.", Role: claim.RoleArchitect, Head: headTwo, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	rig.mergeChild()
	stoppedMergeNotice(t, rig, "the pull request is the merge the next change follows")
	architectsDone(rig)
	if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != waitGeneration {
		t.Fatalf("%s stands at generation %d with change %d open, want %d with change %d still open: the change merged nothing of its own",
			waitChild, got.Generation, got.NextChange, waitGeneration, waitGeneration)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != carried || rows[0].carriedBy != waitGeneration || rows[0].merged ||
		rows[0].withdrawn {
		t.Fatalf("the reasons of %s = %+v, want defect %d carried by change %d and not merged", waitChild, rows, carried, waitGeneration)
	}
	if ended := rig.stored(waitChild).Ended; ended != nil {
		t.Fatalf("the stored wait's end = %+v, want none: change %d merged nothing of its own", ended, waitGeneration)
	}
	staysHeld(rig, phase.Admitted, "todo", "the done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if notice := setBack(rig, waitRoot); notice.Reason != "The daemon set your done on "+waitChild+" back."+heldDoneSetBack {
		t.Fatalf("the set-back = %q, want the held words", notice.Reason)
	}
}

// A child its merge stood in verifying from its task's stop closes on its checks, as any merged
// child does: the read of its checks, each with a pass, closes it, done on the record and in
// Dispatch, with no done written by any actor before.
func TestAStoppedChildItsMergeStoodInVerifyingClosesOnItsChecks(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
}

// The child needs its own merge and a passing Dispatch result. No later merge is supplied.
func TestAChildClosesOnItsOwnChecksWithoutALaterMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	base := claim.IssueBranch(waitRoot)
	seedPR(t, rig.pool, record.PullRequest{Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: base, HeadSHA: headTwo, State: record.PullRequestOpen})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber,
		Base: base, HeadSHA: headTwo, MergeSHA: waitChildMerge, MergedAt: waitMergedAt})
	rig.stands(waitChild, phase.Verifying, "testing")

	want := noResult("c-child", waitChildMerge)
	want.ComparedWith[0].Branch = base
	rig.read(waitChild, answerOf(waitChild, nil, want))
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("before the result the child has %d done writes, want none", got)
	}

	want.PassStands.Answer, want.PassStands.Reason = dispatch.PassStandsYes, ""
	rig.read(waitChild, answerOf(waitChild, nil, want))
	closedOnChecks(t, rig, waitChild)
}

// The child's own merge opens a production check. The later base merge must not open a second
// one when the child closes on its checks, or leave a wait to open one later.
func TestAStackedChildClosesWithOneProductionCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		parentMergesFirst bool
	}{
		{name: "parent merges before child closes", parentMergesFirst: true},
		{name: "child closes before parent merges"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, closeChild, mergeParent := prepareStackedChildProductionCheck(t)
			if tc.parentMergesFirst {
				mergeParent()
			}
			closeChild()
			assertWaitOf(t, rig.pool, waitChild, "", time.Time{})
			if !tc.parentMergesFirst {
				mergeParent()
			}
			checks := childProductionChecks(t, rig)
			if len(checks) != 1 || checks[0].Number != waitChildNumber || checks[0].MergeSHA != waitChildMerge || checks[0].Outcome != record.CheckRecorded {
				t.Fatalf("after both events, production checks = %+v, want only the child's recorded pass", checks)
			}
		})
	}
}

func prepareStackedChildProductionCheck(t *testing.T) (rig *waitRig, closeChild, mergeParent func()) {
	t.Helper()
	rig = newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	base := claim.IssueBranch(waitRoot)
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber,
		Base: base, HeadSHA: headTwo, MergeSHA: waitChildMerge, MergedAt: waitMergedAt})
	rig.stands(waitChild, phase.Verifying, "testing")

	passed := passing("c-child", waitChildMerge)
	passed.ComparedWith[0].Branch = base
	rig.read(waitChild, answerOf(waitChild, nil, passed))
	if got := productionCheck(t, rig.pool, waitChild); got == nil || got.Number != waitChildNumber || got.MergeSHA != waitChildMerge || !got.Open() {
		t.Fatalf("premise: the passing read opened %+v, want an open check on the child's merge", got)
	}
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.ranOut(waitChild, "close_read")
	mustTake(t, "the child's production check passes", rig.report(waitChild, 1, "pass", "the build contains the child's merge", nil))
	mergeParent = func() {
		t.Helper()
		rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, Base: "main",
			HeadSHA: headOne, MergeSHA: waitRootMerge, MergedAt: waitMergedAt.Add(time.Minute)})
	}
	closeChild = func() {
		t.Helper()
		rig.read(waitChild, answerOf(waitChild, nil, passed))
		closedOnChecks(t, rig, waitChild)
	}
	return rig, closeChild, mergeParent
}

func childProductionChecks(t *testing.T, rig *waitRig) []record.ProductionCheck {
	t.Helper()
	var checks []record.ProductionCheck
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		checks, err = record.NewStore().ProductionChecksOfIssue(t.Context(), tx, waitChild)
		return err
	})
	return checks
}

// Removing an unstarted task from the plan lets the stopped child take its recorded merge
// without restarting the task that merged. The earlier merge alone leaves the child held.
func TestAStoppedChildTakesItsMergeWhenThePlanCancelsAnotherTask(t *testing.T) {
	t.Parallel()
	merging := stoppedBeforeItsFirstStep
	merging.place, merging.needs = stepPlace(1), []string{"b"}
	notStarted := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskStopped}
	rig := heldChild(t, merging, notStarted)
	rig.mergeChild()
	stoppedMergeNotice(t, rig, `task "b" is not done`)
	rig.stands(waitChild, phase.Held, "todo")

	updated := ownersPlan(t, waitChild, waitGeneration, 2, givenTask(t, "Do a.", "implementer", "reviewer"))
	updated.Plan.ArtifactID = "plan-artifact"
	mustTake(t, "select a plan that removes task b", rig.fact(updated))
	if tasks := tasksOf(t, rig.pool, rig.engine, waitChild); len(tasks) != 1 {
		t.Fatalf("the selected plan keeps tasks %+v, want only a", tasks)
	}
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
}

// The recorded merge leaves the child held while the other task has only passed its steps.
// When attestation records that task as done, the child enters verifying at its own merge.
func TestFinishingTheOtherTaskStandsAStoppedChildInVerifyingAtItsMerge(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, waitChild, waitGeneration, "b", "head-b"); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, waitChild, waitGeneration, "b", "head-b", nil)
	})
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "its merge before the input's attestation")

	f := &attestationFixture{t: t, pool: rig.pool, engine: rig.engine, issue: rig.issue(waitChild)}
	read, queued := f.queuedRead("b")
	if !queued {
		t.Fatal("no ancestry read was queued for b's passed head")
	}
	f.answerRead(read, "head-b", nil, map[string]string{record.HeadReadKey("b"): "head-b"})
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskDone, stepPlace(1))
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
}

// A child its merge stood in verifying from its task's stop stays there while a check of its goal
// has no pass: the read that answers c-child with no result writes no done, and close-wait.md, which
// the stored wait renders, names the check it waits for.
func TestAStoppedChildItsMergeStoodInVerifyingWaitsForACheckWithNoPass(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("%s's done status writes = %d, want none while a check has no pass", waitChild, got)
	}
	if stored := rig.stored(waitChild); len(stored.Checks) != 1 || stored.Checks[0].ID != "c-child" || stored.Checks[0].Reason != dispatch.PassStandsReasonNoResult {
		t.Fatalf("%s's stored wait's checks = %+v, want c-child with no result", waitChild, stored.Checks)
	}
	document, err := record.CloseWaitDocument(rig.issue(waitChild))
	if err != nil {
		t.Fatalf("render %s's close-wait.md: %v", waitChild, err)
	}
	if !strings.Contains(document, "`c-child`") {
		t.Fatalf("%s's close-wait.md names no c-child:\n%s", waitChild, document)
	}
}

// The merge that stands a stopped child in verifying is still the child's state once Dispatch has
// run the status writes the daemon queued for it. Each write, oldest first, lands as the outbox runs
// it, while Dispatch still shows the status the write observed, and comes back as an issue event of
// the daemon's own session, which the daemon applies. After every echo the child still stands in
// verifying at its generation with the status testing, Dispatch shows testing, and the architect
// above it is told of no re-entry.
func TestTheEchoOfTheDaemonsStatusWritesLeavesAStoppedChildItsMergeStoodInVerifyingThere(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	shown := echoStatusWrites(rig, "todo", 1)
	if got := rig.issue(waitChild); got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != waitGeneration {
		t.Fatalf("after Dispatch's echoes of the daemon's status writes %s stands in %s at status %s and generation %d, want verifying at testing and generation %d",
			waitChild, got.Phase, got.Status, got.Generation, waitGeneration)
	}
	if shown != "testing" {
		t.Fatalf("Dispatch shows %s at %s after the daemon's status writes ran, want testing", shown, waitChild)
	}
	if got := noticesOfKind(t, rig.pool, waitChild, "child-status"); len(got) != 0 {
		t.Fatalf("child-status notices on %s after the echoes = %+v, want none: nothing re-entered", waitChild, got)
	}
}

// echoStatusWrites runs the child's queued Dispatch status writes, oldest first, on a Dispatch that
// shows shown at sequence seq, as the outbox runs them: a write lands only while Dispatch shows the
// status it observed and not already its own (the outbox's statusMoved), and each one that lands
// comes back as an issue event of the daemon's own session, carrying the child's legion label,
// which the rig applies before the next write runs. A write an echo queues runs too. It answers
// the status Dispatch shows at the end.
func echoStatusWrites(rig *waitRig, shown string, seq int64) string {
	rig.t.Helper()
	var ran int64
	for range 10 {
		var next *outboxRow
		for _, row := range issueOutboxOf(rig.t, rig.pool, waitChild, "dispatch_status") {
			if row.id > ran {
				next = &row
				break
			}
		}
		if next == nil {
			return shown
		}
		ran = next.id
		var write record.StatusWrite
		if err := json.Unmarshal(next.payload, &write); err != nil {
			rig.t.Fatalf("decode %s's status write %d: %v", waitChild, next.id, err)
		}
		if shown != write.ObservedStatus || shown == write.Status {
			continue
		}
		shown, seq = write.Status, seq+1
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: shown, Title: waitChild, Parent: waitRoot, Rank: "V",
			ResolvedRepo: waitRepo, HandedOver: true, DaemonActor: true, ClaimKnown: true, StatusChanged: true})
	}
	rig.t.Fatalf("%s's status writes did not settle in 10 writes", waitChild)
	return shown
}

// The owning architect's done on a stopped child that its merge stood in verifying is set back, as
// any done on merged work is, and moves nothing again: one entry into verifying, the testing
// re-asserted over the done at its sequence, and the architect told that its checks or a person
// close it.
//
// The fault it catches is a done that is still a way into verifying, a second entry at the done
// (its control: setBackAndJudge taking the merge again, under which the entry's rows are written
// twice).
func TestAnArchitectsDoneOnAStoppedMergedChildIsOnlySetBack(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	want := []record.StatusWrite{record.OrdinaryStatusWrite("testing", "todo", ""), record.ReassertStatusWrite("testing", "done", 2)}
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the merge's testing, then the testing re-asserted over the done", waitChild, got, want)
	}
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "so its checks or a person close it") {
		t.Fatalf("the set-back = %q, want it to say that the child's checks or a person close it", notice.Reason)
	}
}

// staysHeld fails the test unless the child still stands held from from for its stopped task, at
// status, the one it showed before, with no row for close-wait.md, no read of its checks and no
// testing written: nothing after stood it in verifying.
func staysHeld(rig *waitRig, from phase.Phase, status, after string) {
	rig.t.Helper()
	rig.stands(waitChild, phase.Held, status)
	if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != from || hold.Reason != record.HoldTaskStopped {
		rig.t.Fatalf("%s's hold after %s = %+v, want it held from %s for its stopped task", waitChild, after, hold, from)
	}
	for _, kind := range []string{"close_wait_publish", "close_read"} {
		if got := rig.rows(waitChild, kind); got != 0 {
			rig.t.Fatalf("%s's %s rows after %s = %d, want none", waitChild, kind, after, got)
		}
	}
	if got := rig.statusWrites(waitChild, "testing"); got != 0 {
		rig.t.Fatalf("%s's testing status writes after %s = %d, want none", waitChild, after, got)
	}
}

// The merge of a child held with its task stopped while another task of its plan is not done leaves
// the child held, where its tasks put it (heldChildAfterReplan): #43, a's own pull request on the
// child's own branch, merges; task a, which merges and needs b, stays stopped at no act, and so does
// b, at its implementer's step. The architect is told why the child stays held, naming b, and its
// done then moves nothing.
//
// The fault it catches is a move into verifying that ends only the task that merges while another
// task is stopped (its control: takeStoppedMerge counting a stopped task as done, under which the
// merge's move into verifying fails, since the take of the merge leaves the child held).
func TestAMergeLeavesAStoppedChildHeldWhileAnotherTaskIsOpen(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		mustTake(t, "the owner's stop of b", rig.fact(ownersStop(t, rig.issue(waitChild), "b")))
	})
	mergeInRun(rig)
	stoppedMergeNotice(t, rig, `task "b" is not done`)
	architectsDone(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the done")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
	if notice := setBack(rig, waitRoot); notice.Reason != "The daemon set your done on "+waitChild+" back."+heldDoneSetBack {
		t.Fatalf("the set-back = %q, want the held words", notice.Reason)
	}
}

// A done on a merged child that stays held with its task stopped, written by a session of its tree
// that holds no architect claim, moves nothing: the child's own implementer writes it, the done is
// set back, and the child stays held. The set-back is told on the child and names the session.
//
// The fault it catches is any session's done taken as a way into verifying (its control:
// setBackAndJudge taking the merge, under which the implementer's done stands the child in
// verifying).
func TestAWorkersDoneOnAStoppedMergedChildThatStaysHeldMovesNothing(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	implementer, err := claim.NewToken("legion", waitChild, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("the implementer token of %s: %v", waitChild, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, 'implementer', 1, 'session-implementer', '', 'working', 0, 0, 0, 0)`,
		string(implementer), waitRoot, waitChild); err != nil {
		t.Fatalf("seed the implementer claim of %s: %v", waitChild, err)
	}
	doneBy(rig, "session-implementer")
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the implementer's done")
	want := "Session session-implementer set " + waitChild + " to done, and the daemon set it back." + heldDoneSetBack
	if notice := setBack(rig, waitChild); notice.Reason != want {
		t.Fatalf("the set-back = %q, want %q", notice.Reason, want)
	}
}

// A done on a merged child that stays held with its task stopped, written by the child's own
// architect on its own issue, moves nothing: the done is set back at the child's status, the one
// status write queued for it, and the child stays held. The set-back is told on the child's own
// issue, whose architect wrote the done.
//
// The fault it catches is an architect's done taken as a way into verifying (its control:
// setBackAndJudge taking the merge, under which the child's own architect's done stands it in
// verifying).
func TestTheChildsOwnArchitectsDoneOnAStoppedMergedChildThatStaysHeldMovesNothing(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	// seedArchitectClaimIn records the claim under the session ses.
	seedArchitectClaimIn(t, rig.pool, waitRoot, waitChild, waitGeneration, supervise.StateWorking, "")
	doneBy(rig, "ses")
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "its own architect's done")
	want := []record.StatusWrite{record.ReassertStatusWrite(PhaseStatus(phase.Implementing), "done", 2)}
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the daemon's status re-asserted over the done", waitChild, got, want)
	}
	told := "The daemon set your done on " + waitChild + " back." + heldDoneSetBack
	if notice := setBack(rig, waitChild); notice.Reason != told {
		t.Fatalf("the set-back = %q, want %q", notice.Reason, told)
	}
}

// Another task's recorded pull request merge is not its recorded completion. This stopped
// child still waits until that task is done or left.
func TestAMergeLeavesAStoppedChildHeldBesideAnUnfinishedTaskWithAMerge(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	seedPR(t, rig.pool, ownPullRequestOfB(record.PullRequestMerged))
	rig.mergeChild()
	stoppedMergeNotice(t, rig, `task "b" is not done`)
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

// The merge leaves a stopped child held while another task is still held at its step. In this
// fixture b is held at the implementer's step in the stored plan and a is stopped. When #43
// merges, a stays stopped and b stays held. The notice names b.
//
// The fault it catches is a move into verifying that ends only the task that merges while another
// task is held (its control: takeStoppedMerge counting a held task as done).
func TestAMergeLeavesAStoppedChildHeldWhileAnotherTaskIsHeld(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "b"), "")
		})
		standAsRows(t, rig.pool, waitChild)
	})
	mergeInRun(rig)
	stoppedMergeNotice(t, rig, `task "b" is not done`)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskHeld, stepPlace(1))
}

// The merge of a child held with its task stopped while another task of its plan has passed its
// steps and waits for its attestation, neither done nor left, leaves the child held, where its tasks
// put it (heldChildAwaitingAttestation): a stays stopped and b passed, and the architect is told
// why, naming b.
//
// The fault it catches is a move into verifying that ends only the task that merges while another
// task has passed but is not done (its control: takeStoppedMerge without its read of the plan's
// other tasks, under which the merge stands the child in verifying at status testing).
func TestAMergeLeavesAStoppedChildHeldWhileAnotherTaskAwaitsItsAttestation(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	stoppedMergeNotice(t, rig, `task "b" is not done`)
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
}

// A link read can recheck an already recorded merge during a batch. It is not a new
// merge observation and must not tell the architect that the merge just landed.
// Job daemon-go-krvbs applies this test to dedd2b30: the batch sends the original notice again.
func TestALinkBatchDoesNotRepeatAStoppedMergeNotice(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	stoppedMergeNotice(t, rig, `task "b" is not done`)
	rig.ranOut(waitChild, "notice")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		issue, err := rig.engine.store.Issue(ctx, tx, waitChild)
		if err != nil {
			return err
		}
		if issue == nil {
			t.Fatal("premise: the stopped child has no issue record")
		}
		return rig.engine.settleRoundsAfter(ctx, tx, func(ctx context.Context) error {
			_, err := rig.engine.closeAwaitingMerge(ctx, tx, *issue, nil, "a link read")
			return err
		})
	})
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the link batch")
	if notices := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(notices) != 0 {
		t.Errorf("the link batch repeated the stopped merge notice: %+v", notices)
	}
}

// The boot is the first observation of this merge, not just a recheck of a recorded merge.
// The batched notice control in daemon-go-2t8vk fails here without that callback.
func TestABootLinkReadTellsOfTheFirstStoppedMergeOnce(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	pr := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber)
	if pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("premise: the child's pull request is %+v, want it still open", pr)
	}
	read := linkRead(waitChild, waitRepo, waitChildNumber, record.PullRequestMerged, pr.Branch)
	read.HeadSHA, read.Base, read.MergeSHA, read.MergedAt = headTwo, "main", waitChildMerge, waitMergedAt
	rig.fact(intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
		Issues: map[string]intake.IssueLinks{waitChild: {Seq: 50, Links: []intake.PullRequestLink{{Repo: waitRepo, Number: waitChildNumber}}}},
		Reads:  []intake.PullRequestLinkReadDone{read},
	}})
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "its first merge read at boot")
	stoppedMergeNotice(t, rig, `task "b" is not done`)
}

// Both merge paths wait for boot's link read. Only the stopped child needs a notice
// saying that its task stays stopped.
// The typed-only control daemon-go-hw4lt caught the missing notice when the writer read only stays.
func TestAMergeWaitingForBootKeepsItsPlaceAndOnlyTellsAStoppedChild(t *testing.T) {
	t.Parallel()
	const boot = "boot-with-merges"
	for _, stopped := range []bool{false, true} {
		name := "ordinary"
		if stopped {
			name = "stopped"
		}
		t.Run(name, func(t *testing.T) {
			var rig *waitRig
			key, number := waitRoot, waitRootNumber
			at, status := phase.Merging, "retro"
			if stopped {
				rig = heldChild(t, stoppedBeforeItsFirstStep)
				key, number = waitChild, waitChildNumber
				at, status = phase.Held, "todo"
			} else {
				rig = newWaitRig(t, "")
				rig.seedRoot(at, status)
			}
			rig.engine.AwaitBoot("api", boot)
			if stopped {
				rig.mergeChild()
			} else {
				rig.mergeRoot()
			}
			rig.stands(key, at, status)
			if stopped {
				stoppedMergeNotice(t, rig, "boot must read the running issues' pull request links")
			} else if got := noticesOfKind(t, rig.pool, key, "pr-merged"); len(got) != 0 {
				t.Fatalf("ordinary merge sent a stopped-task notice: %+v", got)
			}

			issue := rig.issue(key)
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := rig.engine.store.PullRequestByNumber(ctx, tx, waitRepo, number)
				if err != nil {
					return err
				}
				s, err := firstScope(ctx, tx, rig.engine, issue)
				if err != nil {
					return err
				}
				outcome, err := rig.engine.closeMerged(ctx, tx, s, pr, nil)
				if err != nil {
					return err
				}
				if !outcome.waitsForBoot || outcome.stays != "" || outcome.moved || len(outcome.holds) != 0 {
					t.Fatalf("merge before boot = %+v, want only a boot deferral", outcome)
				}
				return nil
			})
			rig.apply(boot, intake.DaemonBooted{Boot: 1})
			rig.stands(key, phase.Verifying, "testing")
		})
	}
}

// heldChildAwaitingAttestation is the held child whose run takes task attestations: task b's own
// step passed, so b stands passed on the child's own branch, waiting for the run's final
// attestation, its run naming #45, its own pull request there, open, where bOpened says so. Task a,
// which merges and needs b, started after it on a branch of its own, its join ended on b's passed
// head, its implementer's step ran with #43 as its own pull request, and its owner stopped it there.
// Its rows are written through the store in the daemon's order.
func heldChildAwaitingAttestation(t *testing.T, bOpened bool) *waitRig {
	t.Helper()
	pool := attestationPool(t)
	// The child's run started at its first phase, before either step ran, as a run of this release
	// starts (record.Store.MarkRunStarted), so it takes task attestations.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitChild, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	needed := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)}
	merges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskRunning,
		place: stepPlace(1)}
	rig := heldChildIn(newWaitRigOn(t, pool, ""), needed, merges)
	assertAttestationRun(t, pool, waitChild, waitGeneration)
	ran := waitMergedAt.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		// a's start waited for the join of b, which ended on b's passed head (the workflow's taskJoined).
		if _, err := records.WaitForJoin(ctx, tx, waitChild, waitGeneration, "a", ran); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, waitChild, waitGeneration, "a", "joined-a", map[string]string{"b": "head-b"}); err != nil {
			return err
		}
		if err := records.SetJoinResult(ctx, tx, waitChild, waitGeneration, "a", nil, false); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, waitChild, waitGeneration, "a", record.StepWaitNone, nil)
	})
	// a's arrival at its implementer's step showed the child in implementing's status, which its stop
	// leaves as it was.
	child := rig.issue(waitChild)
	child.Status, child.DispatchStatus = PhaseStatus(phase.Implementing), PhaseStatus(phase.Implementing)
	seedIssue(t, pool, child)
	if bOpened {
		// A run names the own pull request its branch holds at its start (record.Store.StartRun).
		seedPR(t, pool, ownPullRequestOfB(record.PullRequestOpen))
	}
	// The ended run of a's step names #43, by which the done reads the child's merge
	// (record.Store.MergeRunPullRequestRow), and b's ended run is the entry its attestation read takes.
	for _, task := range []planTask{needed, merges} {
		seedRunAt(t, pool, waitChild, waitGeneration, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, waitChild, task.agents[0]), record.RunEntry{Entry: 1}, ran, false)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.StopTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "a"), "the owner stopped it")
	})
	standAsRows(t, pool, waitChild)
	return rig
}

// ownPullRequestOfB is #45, task b's own pull request on the child's own branch, which b's start
// gave it (heldChildAwaitingAttestation), at head-b, in state.
func ownPullRequestOfB(state record.PullRequestState) record.PullRequest {
	return record.PullRequest{State: state, Issue: waitChild, Repo: waitRepo, Number: 45, Branch: claim.IssueBranch(waitChild), Base: "main",
		HeadSHA: "head-b", Failing: []string{}}
}
