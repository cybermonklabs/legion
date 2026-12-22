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
	rig.seedRoot(phase.Implementing, "in_progress")
	seedHeldChild(rig, tasks...)
	return rig
}

func seedHeldChild(rig *waitRig, tasks ...planTask) {
	t := rig.t
	t.Helper()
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
}

// heldMergedChild applies GitHub's merge of #43 to the stopped child.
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
	seedGate(t, rig.pool, record.DesignGate{Issue: waitRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 4, ApprovedVersion: new(4)})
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
	child := rig.issue(waitChild)
	rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: child.LastDispatchSeq + 1, Type: "issue.closed", Status: "done",
		Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: session, PreviousStatus: child.DispatchStatus, StatusChanged: true})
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

func TestAnArchitectsDoneIsSetBackAfterAStoppedChildEntersVerifying(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	prior := rig.issue(waitChild)

	architectsDone(rig)
	rig.stands(waitChild, phase.Verifying, "testing")
	want := record.ReassertStatusWrite("testing", "done", prior.LastDispatchSeq+1)
	want.PreviousStatus = prior.DispatchStatus
	var reasserted []record.StatusWrite
	for _, write := range statusWrites(t, rig.pool, waitChild) {
		if write.Kind == record.ReassertStatusRow {
			reasserted = append(reasserted, write)
		}
	}
	if !slices.Equal(reasserted, []record.StatusWrite{want}) {
		t.Fatalf("%s's status reassertions = %+v, want one %+v", waitChild, reasserted, want)
	}
	if hold := rig.issue(waitChild).Hold; hold != nil {
		t.Fatalf("%s stands in verifying with the hold %+v, want none", waitChild, hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "Read close-wait.md") {
		t.Fatalf("the set-back = %q, want it to point to the existing verification wait", notice.Reason)
	}
}

func TestAMergedParentWaitsForAHeldMergedChildItsArchitectMarkedDone(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	seedHeldChild(rig, stoppedBeforeItsFirstStep)
	rig.mergeChild()
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	architectsDone(rig)
	if child := rig.issue(waitChild); child.Phase != phase.Verifying || child.DispatchStatus != "done" {
		t.Fatalf("child after the architect's status write: phase %s, shown status %s; want verifying with the done write observed", child.Phase, child.DispatchStatus)
	}

	children := []dispatch.IssueChild{{Key: waitChild, Status: "done", SubtreeDone: 1, SubtreeTotal: 1}}
	rig.read(waitRoot, answerOf(waitRoot, children, passing("c-after", waitRootMerge)))
	assertPhase(t, rig.pool, phase.Verifying)
	if beneath := rig.stored(waitRoot).Beneath; len(beneath) != 1 || beneath[0].Key != waitChild {
		t.Fatalf("the parent's stored wait names %+v beneath it, want %s", beneath, waitChild)
	}

	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Done, "done")
	rig.read(waitRoot, answerOf(waitRoot, children, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestTheSetBackOfAHeldMergedChildsDoneDoesNotRestartIt(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	architectsDone(rig)
	if shown := echoStatusWrites(rig, "done", 2); shown != "testing" {
		t.Fatalf("Dispatch shows %s after the set-back, want testing", shown)
	}

	const grandchild = "LEGION-210"
	rig.read(waitChild, answerOf(waitChild, []dispatch.IssueChild{{Key: grandchild, Status: "backlog"}}, passing("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	if wait := rig.stored(waitChild); !wait.GraphKnown || len(wait.OpenChildren) != 1 || wait.OpenChildren[0].Key != grandchild {
		t.Fatalf("counted read has known graph %t and open children %+v, want %s", wait.GraphKnown, wait.OpenChildren, grandchild)
	}
	if got := rig.reassertions(waitChild, "testing"); got != 1 {
		t.Fatalf("testing reassertions after a counted read listing a backlog child = %d, want one", got)
	}
}

func TestTheDaemonsRestoreOfTodoDoesNotRequestANewChangeInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	architectsDone(rig)
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: "issue.updated", Status: "todo",
		Title: waitChild, Parent: waitRoot, Rank: "V", ResolvedRepo: waitRepo, HandedOver: true,
		DaemonActor: true, ClaimKnown: true, StatusChanged: true})
	rig.stands(waitChild, phase.Verifying, "todo")
	if got := rig.issue(waitChild); got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 || got.NextChange != 0 {
		t.Fatalf("after restoring todo: observed status %q, sequence %d, next change %d; want todo at 3 without a new change",
			got.DispatchStatus, got.LastDispatchSeq, got.NextChange)
	}
}

// A held child's own merge ends its next change, including the reason it carried, before its
// checks are read. The change stays at the same generation and needs no architect action.
func TestAStoppedChildsOwnMergeEndsItsNextChangeAndStartsVerification(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	const earlier = waitChildNumber - 2
	child.NextChange, child.NextChanges = waitGeneration, 1
	child.NextChangeFollows, child.NextChangeFollowsRepo = earlier, waitRepo
	seedIssue(t, rig.pool, child)
	var carried int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration - 1,
			Kind: record.DefectKindDefect, Text: "The page is blank after a save.", Role: claim.RoleArchitect, Head: headTwo, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: earlier,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: "earlier-head", Failing: []string{}})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: earlier, HeadSHA: "earlier-head", MergeSHA: "earlier-merge", MergedAt: waitMergedAt.Add(-time.Hour)})
	staysHeld(rig, phase.Admitted, "todo", "replay of the merge its change follows")
	if pr := storedPullRequest(t, rig.pool, waitRepo, earlier); pr == nil || pr.State != record.PullRequestMerged || pr.MergedAsOwn {
		t.Fatalf("the replay of the earlier merge left %+v, want merged history without the own-merge mark", pr)
	}

	rig.mergeChild()
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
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
	if pr := storedPullRequest(t, rig.pool, waitRepo, earlier); pr == nil || pr.State != record.PullRequestMerged || pr.MergedAsOwn {
		t.Fatalf("after the child's own merge, its predecessor is %+v, want unchanged merged history", pr)
	}
}

// The controller's change has no pull request of its own. A relinked merge from the earlier
// generation cannot make its close wait or mark the request as carried by a merge.
func TestAnArchitectsDoneEndsAHeldControllerChangeThatMergedNothingOfItsOwn(t *testing.T) {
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
			Kind: record.DefectKindRequest, Text: "Please revise the change.", Role: claim.RoleController, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	rig.mergeChild()
	staysHeld(rig, phase.Admitted, "todo", "the merge its change follows")
	// A row already recorded by an older daemon must not be taken by the boot sweep either.
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, MergedAsOwn: true, Issue: waitChild, Repo: waitRepo,
		Number: waitChildNumber, Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo,
		MergeSHA: waitChildMerge, MergedAt: waitMergedAt, Failing: []string{}})
	rig.fact(intake.DaemonBooted{Boot: 1})
	rig.stands(waitChild, phase.Held, "todo")
	if got := rig.issue(waitChild); got.NextChange != waitGeneration || !rig.stored(waitChild).Entered.IsZero() {
		t.Fatalf("boot took the earlier merge: next change = %d, want %d and no verification entry", got.NextChange, waitGeneration)
	}
	architectsDone(rig)
	if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 || got.Phase != phase.Done {
		t.Fatalf("%s stands in %s at generation %d with change %d open, want done at generation %d with no change open",
			waitChild, got.Phase, got.Generation, got.NextChange, waitGeneration)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != carried || rows[0].carriedBy != waitGeneration || rows[0].merged ||
		!rows[0].withdrawn {
		t.Fatalf("the reasons of %s = %+v, want request %d carried by change %d withdrawn, not merged", waitChild, rows, carried, waitGeneration)
	}
	if ended := rig.stored(waitChild).Ended; ended != nil {
		t.Fatalf("the stored wait's end = %+v, want none: change %d merged nothing of its own", ended, waitGeneration)
	}
	if got := rig.reassertions(waitChild, "todo"); got != 0 {
		t.Fatalf("%s has %d set-backs of its done, want none", waitChild, got)
	}
}

func TestAHeldChangeWithoutAPullRequestNamesItsRequesterInTheSetBack(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	const requester = "the-asker"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePullRequest(t.Context(), tx, waitRepo, waitChildNumber); err != nil {
			return err
		}
		id, err := records.PutDefect(t.Context(), tx, record.Defect{Issue: child.Key, Generation: child.Generation,
			Kind: record.DefectKindRequest, Role: record.RequesterPerson, Person: requester, Text: "Please revise the change.",
			ReportedAt: rig.now, CarriedBy: child.Generation})
		child.NextChangeRequestID = id
		return err
	})
	child.NextChange, child.NextChanges = child.Generation, 1
	seedIssue(t, rig.pool, child)

	rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done",
		Title: waitChild, Parent: waitRoot, Rank: "V", PersonActor: "another-person", PreviousStatus: child.Status})
	rig.stands(waitChild, phase.Held, child.Status)
	if got := rig.reassertions(waitChild, child.Status); got != 1 {
		t.Fatalf("the other person's done queued %d set-backs, want one", got)
	}
	if notice := setBack(rig, waitChild); !strings.Contains(notice.Reason, "Only "+requester+"'s own close") ||
		strings.Contains(notice.Reason, "Its pull request merged") {
		t.Fatalf("set-back notice = %q, want it to name %s as the requester, not claim a merge", notice.Reason, requester)
	}
}

// A stopped child enters verifying at its merge and closes after a counted pass.
func TestAStoppedChildClosesOnItsChecksAfterItsMerge(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Done, "done")
	if got := rig.issue(waitChild).ClosedOnChecksAt; got == nil {
		t.Fatal("the child was not marked closed on its checks")
	}
	if shown := echoStatusWrites(rig, "todo", 1); shown != "done" {
		t.Fatalf("Dispatch shows %s after the checks pass, want done", shown)
	}
}

// A counted read with no pass keeps the stopped child in verifying and names the missing check.
func TestAStoppedChildWaitsForACheckWithNoPassAfterItsMerge(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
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

// A counted read can run before the set-back's echo, and that echo must not restart the child.
func TestEchoOfAStoppedChildsStatusSetBackDoesNotRestartVerification(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	architectsDone(rig)
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	shown := echoStatusWrites(rig, "done", 2)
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

func TestAMergeStandsAStoppedChildInVerifyingUntilItsChecksPass(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	staysHeld(rig, phase.Admitted, "todo", "the stop")

	rig.mergeChild()
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	if got := rig.issue(waitChild).Hold; got != nil {
		t.Fatalf("a child in verifying still holds %+v after its own merge", got)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})

	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("%s's done status writes = %d before the check passes, want none", waitChild, got)
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
}

func TestRecordedMergeReportsBootDeferralForOrdinaryAndStoppedTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, head, sha string
		number               int
		phase                phase.Phase
		setup                func(*testing.T) *waitRig
	}{
		{"stopped child", waitChild, headTwo, waitChildMerge, waitChildNumber, phase.Held,
			func(t *testing.T) *waitRig { return heldChild(t, stoppedBeforeItsFirstStep) }},
		{"ordinary merge", waitRoot, headOne, waitRootMerge, waitRootNumber, phase.Merging,
			func(t *testing.T) *waitRig {
				rig := newWaitRig(t, "")
				rig.seedRoot(phase.Merging, "retro")
				return rig
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := tc.setup(t)
			seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: tc.key, Repo: waitRepo, Number: tc.number,
				Branch: claim.IssueBranch(tc.key), Base: "main", HeadSHA: tc.head, MergeSHA: tc.sha, MergedAt: waitMergedAt,
				Failing: []string{}})
			rig.engine.AwaitBoot("api", "boot-not-yet-applied")
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				got, err := rig.engine.judgeMergeWait(ctx, tx, tc.key, nil, "check the recorded merge before boot")
				if err != nil {
					return err
				}
				if !got.waits || got.moved || len(got.holds) != 0 {
					t.Fatalf("merge judge before boot = %+v, want a boot wait without a move or a link hold", got)
				}
				return nil
			})
			if got := rig.issue(tc.key).Phase; got != tc.phase {
				t.Fatalf("phase before boot = %s, want %s", got, tc.phase)
			}
		})
	}
}

func TestAStoppedChildReportsItsLinkHoldBeforeBoot(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	link := linkOpenPullRequestToStoppedChild(rig)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, MergeSHA: waitChildMerge, MergedAt: waitMergedAt,
		Failing: []string{}})
	rig.engine.AwaitBoot("api", "boot-not-yet-applied")
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		got, err := rig.engine.judgeMergeWait(ctx, tx, waitChild, nil, "check a linked hold before boot")
		if err != nil {
			return err
		}
		if got.waits || got.moved || len(got.holds) != 1 {
			t.Fatalf("merge judge before boot = %+v; want the hold for %s#%d, not boot or a move", got, link.Repo, link.Number)
		}
		return nil
	})
	staysHeld(rig, phase.Admitted, "todo", "the link that still holds the merge before boot")
}

func TestBootStandsAStoppedChildInVerifyingAtItsRecordedMerge(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, MergeSHA: waitChildMerge, MergedAt: waitMergedAt,
		Failing: []string{}})
	staysHeld(rig, phase.Admitted, "todo", "the merge recorded before boot")

	rig.fact(intake.DaemonBooted{Boot: 1})
	rig.stands(waitChild, phase.Verifying, "todo")
	if got := rig.issue(waitChild).Merge; got.Number != waitChildNumber || got.SHA != waitChildMerge {
		t.Fatalf("%s's merge after boot = %+v, want #%d at %s", waitChild, got, waitChildNumber, waitChildMerge)
	}
	if got := rig.rows(waitChild, "close_read"); got != 1 {
		t.Fatalf("%s's close reads after boot = %d, want one", waitChild, got)
	}
}

func TestBootDoesNotTakeALinkedMergeAsAStoppedChildsOwnMerge(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	link := linkOpenPullRequestToStoppedChild(rig)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: link.Repo, Number: link.Number,
		Branch: "fix/other", Base: claim.IssueBranch(waitChild), Linked: true, MergeSHA: "linked-merge", MergedAt: waitMergedAt,
		Failing: []string{}})
	if got := storedPullRequest(t, rig.pool, link.Repo, link.Number); got == nil || !got.Linked || got.State != record.PullRequestMerged {
		t.Fatalf("linked pull request = %+v, want a recorded linked merge", got)
	}
	rig.fact(intake.DaemonBooted{Boot: 1})
	staysHeld(rig, phase.Admitted, "todo", "boot with only a linked merge")
}

func TestABootTakesAStoppedChildsRecordedOwnMergeWithALegacyBaseMark(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: claim.IssueBranch(waitRoot), HeadSHA: headTwo, MergeSHA: waitChildMerge,
		MergedAt: waitMergedAt, MergedIntoIssueBase: true, Failing: []string{}})
	issue := rig.issue(waitChild)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		waits, requester, err := rig.engine.CloseWaits(ctx, tx, issue)
		if err == nil && (!waits || requester != "") {
			t.Errorf("close decision = (%t, %q), want the own merge to hold the close without naming a requester", waits, requester)
		}
		if err != nil {
			return err
		}
		return rig.engine.RefreshCloseWaits(ctx, tx, waitChild)
	})
	if got := rig.issue(waitChild); !got.ObservedCloseWaits || got.ObservedCloseWaitRequester != "" {
		t.Fatalf("published close decision = (%t, %q), want wait without a requester", got.ObservedCloseWaits, got.ObservedCloseWaitRequester)
	}
	rig.fact(intake.DaemonBooted{Boot: 1})
	rig.stands(waitChild, phase.Verifying, "todo")
}

func TestFinishingAnActiveTaskTakesAMergeWhenTheStoppedChildBecomesHeld(t *testing.T) {
	t.Parallel()
	last := stepPlace(2)
	rig := heldChild(t,
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, state: record.TaskRunning, place: last},
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskStopped,
			place: stepPlace(1), needs: []string{"b"}})
	rig.mergeChild()
	if got := rig.issue(waitChild); got.Phase != phase.Testing || got.Hold != nil || got.Merge.SHA != waitChildMerge {
		t.Fatalf("with b still testing, the child stands in %s with hold %+v and merge %+v, want testing at its recorded merge",
			got.Phase, got.Hold, got.Merge)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskRunning, last)

	taskMovesRaw(t, rig.pool, rig.engine, waitChild, "b", TriggerTesterPassed, "")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskDone, last)
	got := rig.issue(waitChild)
	if got.Phase != phase.Verifying || got.Merge.Number != waitChildNumber || got.Merge.SHA != waitChildMerge {
		t.Fatalf("%s after b finishes stands in %s at merge %+v, want verifying at #%d at %s",
			waitChild, got.Phase, got.Merge, waitChildNumber, waitChildMerge)
	}
	if got := rig.rows(waitChild, "close_read"); got != 1 {
		t.Fatalf("%s's close reads after b finishes = %d, want one", waitChild, got)
	}
}

func TestClosingTheLinkedPullRequestResumesAStoppedChildsVerification(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	linked := linkOpenPullRequestToStoppedChild(rig)
	rig.mergeChild()
	staysHeld(rig, phase.Admitted, "todo", "its merge while a linked pull request is open")

	rig.fact(intake.PullRequestClosed{Repo: linked.Repo, Number: linked.Number, UpdatedAt: linkedAt.Add(time.Minute)})
	staysHeld(rig, phase.Admitted, "todo", "the linked pull request's close before the branch read")
	rig.fact(intake.PullRequestBranchReadDone{Issue: waitChild, Generation: waitGeneration, Repo: linked.Repo, Number: linked.Number})
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
}

func TestAStoppedChildsOwnMergeTakesItToVerifyingRegardlessOfBase(t *testing.T) {
	t.Parallel()
	rig := heldChildIn(newWaitRig(t, claim.RoleTester), stoppedBeforeItsFirstStep)
	childBranch, parentBranch := claim.IssueBranch(waitChild), claim.IssueBranch(waitRoot)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo,
		Number: waitRootNumber, Branch: parentBranch, Base: childBranch, HeadSHA: headOne, Failing: []string{}})
	const waiting = "LEGION-210"
	after := waitMergedAt.Add(-time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waiting, Tree: waiting, Project: "LEGION", Repo: waitRepo, GitHubRepo: waitRepo,
		DefaultBranch: "main", Title: waiting, Phase: phase.Done, Status: record.DoneStatus, Generation: 1}, phase.Done)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records, branch := record.NewStore(), claim.IssueBranch(waiting)
		if err := records.PutPullRequest(t.Context(), tx, record.PullRequest{State: record.PullRequestMerged,
			Issue: waiting, Repo: waitRepo, Number: 77, Branch: branch, Base: childBranch, HeadSHA: "head-waiting",
			MergeSHA: "merge-waiting", MergedAt: after, MergedIntoIssueBase: true, Failing: []string{}}); err != nil {
			return err
		}
		return records.SetStackedCheckWait(t.Context(), tx, waiting, branch, childBranch, after)
	})
	assertStackedWait(t, rig.pool, waiting, childBranch, after)
	reads := &stoppedMergeRecords{Store: rig.engine.store}
	rig.engine.store = reads
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo,
		Base: parentBranch, MergedAt: waitMergedAt})
	rig.stands(waitChild, phase.Verifying, "todo")
	if got := rig.issue(waitChild).Merge.Number; got != waitChildNumber {
		t.Fatalf("the merge that started verification was #%d, want the child's own #%d", got, waitChildNumber)
	}
	if got := rig.rows(waitChild, "close_read"); got != 1 {
		t.Fatalf("close reads after the child's own merge = %d, want one", got)
	}
	if got := reads.ownReads; got != 1 {
		t.Fatalf("the merge read its own pull request %d times, want one ownership selection", got)
	}
	if row := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber); row == nil || !row.MergedIntoIssueBase {
		t.Fatalf("the stopped child's merge = %+v, want the inherited base mark", row)
	}
	if told := noticesOf(t, rig.pool, waitRoot, record.BaseMergedNotice); len(told) != 1 || !strings.Contains(told[0].Reason, "still based on its branch "+childBranch) {
		t.Fatalf("the parent's base-merged notices = %+v, want one naming its pull request's base", told)
	}
	assertStackedWait(t, rig.pool, waiting, parentBranch, waitMergedAt)
}

type stoppedMergeRecords struct {
	record.Store
	ownReads       int
	refuseSnapshot bool
}

func (s *stoppedMergeRecords) MergeRunPullRequestRow(ctx context.Context, tx pgx.Tx, key string) (*record.PullRequest, error) {
	if key == waitChild {
		s.ownReads++
	}
	return s.Store.MergeRunPullRequestRow(ctx, tx, key)
}

func (s *stoppedMergeRecords) PutMergeSnapshot(ctx context.Context, tx pgx.Tx, key string, merge record.Merge) (bool, error) {
	if s.refuseSnapshot {
		return false, nil
	}
	return s.Store.PutMergeSnapshot(ctx, tx, key, merge)
}

func TestAStoppedChildDoesNotVerifyAtAnUnsavedMergeSnapshot(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.Merge = record.Merge{Number: waitChildNumber - 1, Repo: waitRepo, MergedAt: waitMergedAt.Add(-time.Hour)}
	seedIssue(t, rig.pool, child)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, MergeSHA: waitChildMerge, MergedAt: waitMergedAt})
	rig.engine.store = &stoppedMergeRecords{Store: rig.engine.store, refuseSnapshot: true}
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		outcome, err := rig.engine.takeRecordedMerge(ctx, tx, child, nil)
		if err != nil {
			return err
		}
		if outcome.moved {
			t.Fatal("the stopped child entered verification even though its own merge snapshot was not stored")
		}
		return nil
	})
	staysHeld(rig, phase.Admitted, "todo", "the snapshot write that did not replace the earlier merge")
}

func linkOpenPullRequestToStoppedChild(rig *waitRig) intake.PullRequestLink {
	rig.t.Helper()
	link := intake.PullRequestLink{Repo: waitRepo, Number: 95}
	rig.fact(linkEvent(rig.t, rig.pool, waitChild, waitRoot, 2, link))
	rig.fact(linkRead(waitChild, link.Repo, link.Number, record.PullRequestOpen, "fix/other"))
	if pr := storedPullRequest(rig.t, rig.pool, link.Repo, link.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen {
		rig.t.Fatalf("the child does not have the expected open linked pull request: %+v", pr)
	}
	return link
}

// The worker's done cannot stand a child in verifying while a linked pull request holds it.
func TestAWorkersDoneLeavesAHeldMergedChildHeld(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	linkOpenPullRequestToStoppedChild(rig)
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
	staysHeld(rig, phase.Admitted, "todo", "the implementer's done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if notice := setBack(rig, waitChild); !strings.Contains(notice.Reason, "Session session-implementer set ") ||
		strings.Contains(notice.Reason, "close-wait.md") || strings.Contains(notice.Reason, "Write done") {
		t.Fatalf("the set-back should name the worker without directing anyone to close the held child or read a wait it does not have: %q", notice.Reason)
	}
}

// The child's own architect receives its set-back; that done also cannot end the link hold.
func TestTheChildsOwnArchitectsDoneLeavesAHeldMergedChildHeld(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	linkOpenPullRequestToStoppedChild(rig)
	rig.mergeChild()
	// seedArchitectClaimIn records the claim under the session ses.
	seedArchitectClaimIn(t, rig.pool, waitRoot, waitChild, waitGeneration, supervise.StateWorking, "")
	seq := rig.issue(waitChild).LastDispatchSeq + 1
	doneBy(rig, "ses")
	staysHeld(rig, phase.Admitted, "todo", "its own architect's done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	want := []record.StatusWrite{record.ReassertStatusWrite("todo", "done", seq)}
	want[0].PreviousStatus = "todo"
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status rows = %+v, want %+v: the daemon's todo re-asserted over the done", waitChild, got, want)
	}
	if notice := setBack(rig, waitChild); !strings.HasPrefix(notice.Reason, "You set "+waitChild+" to done.") ||
		strings.Contains(notice.Reason, "close-wait.md") || strings.Contains(notice.Reason, "Write done") {
		t.Fatalf("the set-back should address its writer without directing it to close the held child or read a wait it does not have: %q", notice.Reason)
	}
}

// Another stopped task still blocks verification at the merging task's own merge.
func TestAStoppedChildWaitsAtItsMergeWhileAnotherTaskIsStopped(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		mustTake(t, "the owner's stop of b", rig.fact(ownersStop(t, rig.issue(waitChild), "b")))
	})
	mergeInRun(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "its merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
	told := noticesOf(t, rig.pool, waitChild, "pr-merged")
	if len(told) != 1 || !strings.Contains(told[0].Reason, `task "b" is not done`) || strings.Contains(told[0].Reason, "not merging") {
		t.Fatalf("the merge notices = %+v, want one naming b as the task that holds verification", told)
	}
}

func TestAMergingTaskStoppedAtItsMergeNamesTheTaskThatHoldsIt(t *testing.T) {
	t.Parallel()
	a, b := stoppedBeforeItsFirstStep, stoppedBeforeItsFirstStep
	a.place, a.needs = record.TaskPlace{Kind: record.PlaceMerge}, []string{"b"}
	b.id, b.place = "b", stepPlace(1)
	rig := heldChild(t, a, b)
	issue := rig.issue(waitChild)
	pr := recordedPullRequestOf(t, rig.pool, waitChild, "a")
	if pr == nil {
		t.Fatal("the merging task has no recorded pull request")
	}
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		scope, err := pullRequestScope(ctx, rig.engine.store, tx, issue, *pr)
		if err == nil && !scope.awaitsMerge() {
			t.Fatal("the fixture's stopped task does not stand at its merge")
		}
		return err
	})
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, "todo", "the other stopped task")
	told := noticesOf(t, rig.pool, waitChild, "pr-merged")
	if len(told) != 1 || !strings.Contains(told[0].Reason, `task "b" is not done`) {
		t.Fatalf("the stopped merging task's notices are %+v, want one naming b as the task that holds verification", told)
	}
}

// A stopped child waits for the other task's recorded completion, not a pull request snapshot.
func TestAStoppedChildWaitsForAnInputThatHasPassedButIsNotDone(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	seedPR(t, rig.pool, ownPullRequestOfB(record.PullRequestMerged))
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "its merge before the other task is done")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

func TestAnInputsMergeDoesNotReplaceItsRecordedCompletion(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "its merge while the input's pull request is open")

	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b", MergedAt: rig.now})
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the other task's merge before its recorded completion")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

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
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, PhaseStatus(phase.Implementing))
}

// A held task at its step still blocks verification at the merging task's own merge.
func TestAStoppedChildWaitsAtItsMergeWhileAnotherTaskIsHeld(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "b"), "")
		})
		standAsRows(t, rig.pool, waitChild)
	})
	mergeInRun(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "its merge")
	told := noticesOf(t, rig.pool, waitChild, "pr-merged")
	if len(told) != 1 || !strings.Contains(told[0].Reason, `task "b" is not done`) {
		t.Fatalf("the merge notices = %+v, want one naming b as the task that holds verification", told)
	}
	architectsDone(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the architect's done")
	if got := rig.reassertions(waitChild, PhaseStatus(phase.Implementing)); got != 1 {
		t.Fatalf("reassertions after the architect's done = %d, want one restoring the held child's status", got)
	}
	if notice := setBack(rig, waitRoot); !strings.Contains(notice.Reason, "still held with a stopped task") {
		t.Fatalf("the set-back = %q, want it to tell the architect the child is still held", notice.Reason)
	}
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskHeld, stepPlace(1))
}

// The child's merge cannot stand in for an input's attestation, and writing done does not help.
func TestAnArchitectsDoneDoesNotBypassAnOpenAttestationAfterAMerge(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "its merge")
	architectsDone(rig)
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the done")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
	if got := rig.reassertions(waitChild, PhaseStatus(phase.Implementing)); got != 1 {
		t.Fatalf("reassertions after the architect's done = %d, want one restoring the held child's status", got)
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
	// The ended run of a's step names #43, the child's own merge. The run of b's step is the entry
	// its attestation read takes.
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
