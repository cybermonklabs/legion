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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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

// heldMergedChild applies the own pull request's merge without a Dispatch status request.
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

func TestAHeldChildsOwnMergeEndsItsNextChangeAndEntersVerifying(t *testing.T) {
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
}

func TestAReplayOfTheEarlierMergeDoesNotEndAHeldChildsNextChange(t *testing.T) {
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
	staysHeld(rig, phase.Admitted, "todo", "the earlier merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
}

func TestAnArchitectsDoneEndsAHeldControllerChangeThatMergedNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := heldChildFollowingItsMerge(t)
	child := rig.issue(waitChild)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		id, err := record.NewStore().PutDefect(ctx, tx, record.Defect{Issue: child.Key, Generation: child.Generation,
			Kind: record.DefectKindRequest, Role: claim.RoleController, Text: "Please revise the change.", ReportedAt: rig.now,
			CarriedBy: child.Generation})
		if err != nil {
			return err
		}
		child.NextChangeRequestID = id
		return rig.engine.WriteIssue(ctx, tx, child)
	})
	rig.mergeChild()
	staysHeld(rig, phase.Admitted, "todo", "the earlier merge")
	rig.fact(observedHeldChildClose(rig, "session-architect"))
	if got := rig.issue(waitChild); got.Phase != phase.Done || got.Generation != child.Generation || got.NextChange != 0 {
		t.Fatalf("the architect's close left the controller's change in %+v, want done at generation %d with no open change", got, child.Generation)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != child.NextChangeRequestID || rows[0].merged || !rows[0].withdrawn {
		t.Fatalf("the reasons after the close = %+v, want request %d withdrawn, not merged", rows, child.NextChangeRequestID)
	}
	if rig.stored(waitChild).Ended != nil || rig.reassertions(waitChild, "todo") != 0 {
		t.Fatal("the architect's close recorded a change end by merge or queued a set-back")
	}
}

func TestAHeldChangeWithoutAPullRequestNamesItsRequesterInTheSetBack(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	const requester = "the-asker"
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePullRequest(ctx, tx, waitRepo, waitChildNumber); err != nil {
			return err
		}
		id, err := records.PutDefect(ctx, tx, record.Defect{Issue: child.Key, Generation: child.Generation,
			Kind: record.DefectKindRequest, Role: record.RequesterPerson, Person: requester, Text: "Please revise the change.",
			ReportedAt: rig.now, CarriedBy: child.Generation})
		if err != nil {
			return err
		}
		child.NextChange, child.NextChanges, child.NextChangeRequestID = child.Generation, 1, id
		return rig.engine.WriteIssue(ctx, tx, child)
	})
	done := observedHeldChildClose(rig, "")
	done.PersonActor = "another-person"
	rig.fact(done)
	staysHeld(rig, phase.Admitted, child.Status, "the other person's close")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	want := record.ReassertStatusWrite(child.Status, record.DoneStatus, done.Seq)
	want.PreviousStatus = done.PreviousStatus
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, []record.StatusWrite{want}) {
		t.Fatalf("status writes = %+v, want only the proved restore %+v", got, want)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != child.NextChangeRequestID || rows[0].merged || rows[0].withdrawn {
		t.Fatalf("the reasons after the refused close = %+v, want request %d unchanged", rows, child.NextChangeRequestID)
	}
	if told := noticesOfKind(t, rig.pool, waitChild, "close-waits"); len(told) != 1 ||
		!strings.Contains(told[0].Reason, "Only "+requester+" closes the issue") ||
		strings.Contains(told[0].Reason, "Its pull request merged") {
		t.Fatalf("close-waits notices = %+v, want one naming %s as the requester without claiming a merge", told, requester)
	}
}

// observedHeldChildClose models an older close event reaching the daemon. Dispatch's source
// refusals are exercised at the Dispatch boundary, not by this workflow rig.
func observedHeldChildClose(rig *waitRig, session string) intake.DispatchIssue {
	rig.t.Helper()
	child := rig.issue(waitChild)
	return intake.DispatchIssue{Key: child.Key, ResolvedRepo: child.Repo, Seq: child.LastDispatchSeq + 1,
		Type: "issue.closed", Status: record.DoneStatus, Title: child.Title, Parent: waitRoot, Rank: child.Rank,
		ActorSession: session, StatusRights: true, StatusChanged: true, PreviousStatus: child.DispatchStatus}
}

func TestAMergedParentWaitsForAHeldMergedChildItsArchitectMarkedDone(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	seedHeldChild(rig, stoppedBeforeItsFirstStep)
	rig.mergeChild()
	rig.fact(observedHeldChildClose(rig, "session-architect"))
	if child := rig.issue(waitChild); child.Phase != phase.Verifying || child.DispatchStatus != record.DoneStatus {
		t.Fatalf("the child after the observed close = %s/%s, want verifying with the close observed", child.Phase, child.DispatchStatus)
	}
	children := []dispatch.IssueChild{{Key: waitChild, Status: record.DoneStatus, SubtreeDone: 1, SubtreeTotal: 1}}
	rig.read(waitRoot, answerOf(waitRoot, children, passing("c-after", waitRootMerge)))
	assertPhase(t, rig.pool, phase.Verifying)
	if beneath := rig.stored(waitRoot).Beneath; len(beneath) != 1 || beneath[0].Key != waitChild {
		t.Fatalf("the parent's stored wait names %+v beneath it, want %s", beneath, waitChild)
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Done, record.DoneStatus)
	rig.read(waitRoot, answerOf(waitRoot, children, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestTheSetBackOfAHeldMergedChildsDoneDoesNotRestartIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, told, noticeStart string
		role                             claim.Role
	}{
		{name: "owning architect", session: "session-architect", told: waitRoot, noticeStart: "You set "},
		{name: "worker", session: "session-implementer", told: waitChild, noticeStart: "Session session-implementer set ", role: claim.RoleImplementer},
		{name: "child architect", session: "ses", told: waitChild, noticeStart: "You set ", role: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
			switch tc.role {
			case claim.RoleImplementer:
				seedRunClaim(t, rig.pool, waitChild, tc.role, waitGeneration, "working", "", tc.session)
			case claim.RoleArchitect:
				seedArchitectClaimIn(t, rig.pool, waitRoot, waitChild, waitGeneration, supervise.StateWorking, "")
			}
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			shown := echoStatusWrites(rig, "todo", 1)
			if shown != "testing" {
				t.Fatalf("before the close, Dispatch shows %s, want testing after the counted read", shown)
			}
			rig.ranOut(waitChild, string(record.OutboxKindDispatchStatus))
			done := observedHeldChildClose(rig, tc.session)
			done.StatusRights = tc.role != claim.RoleImplementer
			rig.fact(done)
			want := record.ReassertStatusWrite("testing", record.DoneStatus, done.Seq)
			want.PreviousStatus = "testing"
			if writes := statusWrites(t, rig.pool, waitChild); !slices.Equal(writes, []record.StatusWrite{want}) {
				t.Fatalf("status writes after the observed close = %+v, want only %+v", writes, want)
			}
			if told := noticesOfKind(t, rig.pool, tc.told, "close-waits"); !slices.ContainsFunc(told, func(n record.Notice) bool {
				return strings.HasPrefix(n.Reason, tc.noticeStart+waitChild+" to done. The daemon will try to restore its status.")
			}) {
				t.Fatalf("close-waits notices on %s = %+v, want the refused close named", tc.told, told)
			}
			if shown := echoStatusWrites(rig, record.DoneStatus, done.Seq); shown != "testing" {
				t.Fatalf("Dispatch shows %s after the set-back, want testing", shown)
			}
			const grandchild = "LEGION-210"
			rig.read(waitChild, answerOf(waitChild, []dispatch.IssueChild{{Key: grandchild, Status: "backlog"}}, passing("c-child", waitChildMerge)))
			rig.stands(waitChild, phase.Verifying, "testing")
			if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != 0 {
				t.Fatalf("the set-back echo re-entered %s: %+v", waitChild, got)
			}
			if wait := rig.stored(waitChild); len(wait.OpenChildren) != 1 || wait.OpenChildren[0].Key != grandchild {
				t.Fatalf("counted read has open children %+v, want %s", wait.OpenChildren, grandchild)
			}
		})
	}
}

func TestTheDaemonsRestoreOfTodoDoesNotRequestANewChangeInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	done := observedHeldChildClose(rig, "session-architect")
	rig.fact(done)
	if shown := echoStatusWrites(rig, record.DoneStatus, done.Seq); shown != "todo" {
		t.Fatalf("Dispatch shows %s after the set-back before a counted read, want todo", shown)
	}
	rig.stands(waitChild, phase.Verifying, "todo")
	if got := rig.issue(waitChild); got.DispatchStatus != "todo" || got.LastDispatchSeq != done.Seq+1 || got.Generation != waitGeneration || got.NextChange != 0 {
		t.Fatalf("after the daemon restored todo, the child = %+v, want the same verifying generation at the echo's sequence", got)
	}
}

func TestAHeldMergedChildClosesOnItsChecks(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Done, "done")
	if got := rig.issue(waitChild).ClosedOnChecksAt; got == nil {
		t.Fatal("the child was not marked closed on its checks")
	}
	if got := rig.statusWrites(waitChild, "done"); got != 1 {
		t.Fatalf("%s's done status writes = %d, want one after the passing read", waitChild, got)
	}
}

func TestAHeldMergedChildWaitsForACheckWithNoPass(t *testing.T) {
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

func TestTheDaemonStatusEchoDoesNotReenterAHeldMergedChild(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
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
		rig.observe(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: shown, Title: waitChild, Parent: waitRoot, Rank: "V",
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

func TestAHeldChildEntersVerificationWhenItsOwnPullRequestMerges(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, "todo")
	var want []record.StatusWrite
	if got := statusWrites(t, rig.pool, waitChild); !slices.Equal(got, want) {
		t.Fatalf("%s's status writes = %+v, want only %+v", waitChild, got, want)
	}
	if hold := rig.issue(waitChild).Hold; hold != nil {
		t.Fatalf("%s stands in verifying with hold %+v, want none", waitChild, hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
}

func TestAHeldChildsMergeWaitsForAnotherOpenTask(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		mustTake(t, "the owner's stop of b", rig.fact(ownersStop(t, rig.issue(waitChild), "b")))
	})
	mergeInRun(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the merge")
	done := observedHeldChildClose(rig, "session-architect")
	rig.fact(done)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the architect's close")
	want := record.ReassertStatusWrite(PhaseStatus(phase.Implementing), record.DoneStatus, done.Seq)
	want.PreviousStatus = done.PreviousStatus
	if got := statusWrites(t, rig.pool, waitChild); !slices.Contains(got, want) {
		t.Fatalf("the architect's close queued status writes %+v, want its proved restore %+v", got, want)
	}
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
}

func TestAStoppedChildsEarlierMergeDoesNotSwallowItsParkWithALinkChange(t *testing.T) {
	t.Parallel()
	rig := heldChildFollowingItsMerge(t)
	linkDeploy(t, rig.pool, rig.apply, waitChild, waitRoot, 2, "deploy")
	rig.mergeChild()
	staysHeld(rig, phase.Admitted, "todo", "the earlier merge")

	park := linkEvent(t, rig.pool, waitChild, waitRoot, 3)
	park.Status, park.StatusChanged, park.PersonActor = "backlog", true, "person"
	mustSpend(t, "the park with a link removal", rig.fact(park))

	if got := rig.issue(waitChild); got.Phase != phase.Done {
		t.Errorf("the park with a link removal left the child in %s, want done", got.Phase)
	}
	if notices := noticesOfKind(t, rig.pool, waitChild, "child-status"); len(notices) != 1 ||
		!strings.Contains(notices[0].Reason, waitChild+" is backlog") {
		t.Errorf("the park sent child-status notices %+v, want one saying the child is in backlog", notices)
	}
}

func TestAStoppedChildsEarlierMergeDoesNotSwallowTheClosedUnmergedNotice(t *testing.T) {
	t.Parallel()
	rig := heldChildFollowingItsMerge(t)
	linkDeploy(t, rig.pool, rig.apply, waitChild, waitRoot, 2, "deploy")
	rig.mergeChild()
	mustSpend(t, "the close of "+linkedPR, rig.fact(deployClosed))
	readBranches(t, rig.pool, rig.apply, waitChild)

	staysHeld(rig, phase.Admitted, "todo", "the last pull request closing unmerged")
	if notices := noticesOfKind(t, rig.pool, waitChild, "pr-closed-unmerged"); len(notices) != 1 ||
		!strings.Contains(notices[0].Reason, linkedPR) {
		t.Fatalf("the close sent pr-closed-unmerged notices %+v, want one naming %s", notices, linkedPR)
	}
}

func heldChildFollowingItsMerge(t *testing.T) *waitRig {
	t.Helper()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	child.NextChangeFollows, child.NextChangeFollowsRepo = waitChildNumber, waitRepo
	seedIssue(t, rig.pool, child)
	return rig
}

func TestAStoppedChildsMergeStillSendsAMergeNoticeWhileAnotherTaskIsOpen(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		mustTake(t, "the owner's stop of b", rig.fact(ownersStop(t, rig.issue(waitChild), "b")))
	})
	mergeInRun(rig)

	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the merge")
	if notices := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(notices) != 1 ||
		!strings.Contains(notices[0].Reason, "sjawhar/legion#43") {
		t.Fatalf("the merge sent pr-merged notices %+v, want one naming sjawhar/legion#43", notices)
	}
}

func TestAMergeReasksTheTasksReviewEvenWithAStaleStoppedChildPhase(t *testing.T) {
	t.Parallel()
	a := stoppedBeforeItsFirstStep
	a.state, a.place, a.needs = record.TaskRunning, stepPlace(2), []string{"b"}
	b := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskStopped}
	rig := heldChild(t, a, b)
	child := rig.issue(waitChild)
	// The aggregate phase is a copy; only the task rows decide whether the review round is open.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutStanding(t.Context(), tx, child, record.PhaseCopy{
			Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
		})
	})
	reviewer := agentClaim(t, waitChild, "reviewer")
	seedClaimSession(t, rig.pool, reviewer, "ses-reviewer")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitChild, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "a", StepPlace: 2,
		HandoffRecord: "review-a", HandoffVersion: 1, Summary: "reviewed",
		Decision: &record.ReviewDecision{State: "approved", Head: headTwo}})

	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headOne, MergedAt: rig.now.Add(time.Second)})

	if notices := noticesOfKind(t, rig.pool, waitChild, "review-stuck"); len(notices) != 1 || notices[0].Summary != byMerge {
		t.Fatalf("review-stuck notices = %+v, want one from the merge at a different head than the approval", notices)
	}
}

func TestAHeldChildsMergeEntersVerifyingBesideAnAlreadyMergedTask(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	seedPR(t, rig.pool, ownPullRequestOfB(record.PullRequestMerged))
	rig.mergeChild()
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, PhaseStatus(phase.Implementing))
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

// The other order of the test above: task a's merge comes while b, which a needs, waits for its
// own merge, so the child stays held; b's merge then lets a's merge through, and the child enters
// verifying at a's merge.
func TestAHeldChildsMergeEntersVerifyingOnceItsOtherTaskMerges(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "a's merge")
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: 45, MergeSHA: waitLaterMerge, HeadSHA: "head-b", MergedAt: rig.now})
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo, PhaseStatus(phase.Implementing))
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

// The owner's stop of the one task, whose own pull request merged while it worked, holds the child
// with that merge recorded and no other task to wait for: the child enters verifying at the stop.
func TestAChildStoppedAfterItsMergeEntersVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Admitted, "todo")
	seedArchitectClaim(t, rig.pool, waitRoot)
	mustTake(t, "version 1", rig.fact(ownersPlan(t, waitChild, waitGeneration, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
	firstStep(t, rig.pool, rig.engine, waitChild)
	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitChildNumber, Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo,
		UpdatedAt: rig.now})
	mergeInRun(rig)
	rig.stands(waitChild, phase.Implementing, PhaseStatus(phase.Implementing))
	mustTake(t, "the owner's stop of a", rig.fact(ownersStop(t, rig.issue(waitChild), "a")))
	rig.stands(waitChild, phase.Verifying, PhaseStatus(phase.Implementing))
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
}

func TestAHeldChildsMergeWaitsForAnotherHeldTask(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "b"), "")
		})
		standAsRows(t, rig.pool, waitChild)
	})
	mergeInRun(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskHeld, stepPlace(1))
}

func TestAHeldChildsMergeWaitsForAnotherTasksAttestation(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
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
