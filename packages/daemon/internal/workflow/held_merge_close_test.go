package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldMergedChild is the wait rig's tree with its child LEGION-209 held with its task stopped,
// holding tasks, whose pull request #43 on its own branch then merged: the root stands in
// implementing, the child is held from heldFrom, and the root's architect holds its claim as
// session-architect. Task a is the plan's task that merges, on the child's own branch, so #43 is
// its own pull request; any other task stands on legion/LEGION-209.<id>. The merge comes while the
// child stands held, which does not await its merge (awaitsMerge), so the merge moves it nowhere.
// role is the project's production check, "" for none.
func heldMergedChild(t *testing.T, role claim.Role, heldFrom phase.Phase, tasks ...planTask) *waitRig {
	t.Helper()
	rig := newWaitRig(t, role)
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: heldFrom, Reason: record.HoldTaskStopped},
		Generation: waitGeneration, Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, rig.pool, waitChild, waitGeneration, tasks...)
	for _, task := range tasks {
		branch := claim.IssueBranch(waitChild)
		if task.id != "a" {
			branch += "." + task.id
		}
		seedTaskBranch(t, rig.pool, waitChild, task.id, branch)
	}
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedArchitectClaim(t, rig.pool, waitRoot)
	rig.mergeChild()
	return rig
}

// stoppedBeforeItsFirstStep is the child's one task, a, stopped before its first step went out:
// at no act, as the owner's stop leaves a task that never ran, so the child is held from admitted.
var stoppedBeforeItsFirstStep = planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
	state: record.TaskStopped}

// architectsDone is the root's architect writing done on the child, as its owning architect.
func architectsDone(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
		ActorSession: "session-architect"})
}

// setBack is the one close-waits notice told on the root, whose architect wrote the done: the
// set-back of that done.
func setBack(rig *waitRig) record.Notice {
	rig.t.Helper()
	notices := noticesOfKind(rig.t, rig.pool, waitRoot, "close-waits")
	if len(notices) != 1 {
		rig.t.Fatalf("close-waits notices on %s = %+v, want the one set-back of the done its architect wrote", waitRoot, notices)
	}
	return notices[0]
}

// The owning architect's done on a child held with its task stopped, whose own pull request merged
// in this generation, stands the child in verifying at that merge in the same move: the done is set
// back, the child stands there with the status testing and no hold, its task done at its merge, its
// merge snapshot that merge's, its stored wait written with the entry's moment and the read it
// waits for, one row for close-wait.md, one read of its checks, and one close-waits notice of the
// entry, beside the set-back's on the root, whose architect wrote the done.
//
// The fault it catches is a done set back over a child its merge moved nowhere, which leaves it
// held, where nothing reads its checks (its control: architectsDoneSetBack without the move, under
// which the child stays held).
func TestAnArchitectsDoneStandsAHeldMergedChildInVerifying(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, "", phase.Admitted, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	rig.stands(waitChild, phase.Verifying, "testing")
	child := rig.issue(waitChild)
	if child.Hold != nil {
		t.Fatalf("%s stands in verifying with the hold %+v, want none", waitChild, child.Hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if want := (recordMerge{waitChildNumber, headTwo, waitChildMerge, "main", waitRepo}); recordMergeOf(child) != want || !child.Merge.MergedAt.Equal(waitMergedAt) {
		t.Fatalf("%s's merge snapshot = %+v, want %+v merged at %s", waitChild, child.Merge, want, waitMergedAt)
	}
	if child.CloseWaitSince == nil || !child.CloseWaitSince.Equal(waitMergedAt) {
		t.Fatalf("%s waits since %v, want GitHub's merged_at %s", waitChild, child.CloseWaitSince, waitMergedAt)
	}
	if stored := rig.stored(waitChild); stored.Entered.IsZero() || stored.Closed != nil || stored.Unread == nil {
		t.Fatalf("%s's stored wait = %+v, want the entry's moment and the read it waits for", waitChild, stored)
	}
	for kind, want := range map[string]int{"close_wait_publish": 1, "close_read": 1} {
		if got := rig.rows(waitChild, kind); got != want {
			t.Fatalf("%s's %s rows = %d, want %d", waitChild, kind, got, want)
		}
	}
	if tested, closed := rig.statusWrites(waitChild, "testing"), rig.statusWrites(waitChild, "done"); tested != 1 || closed != 0 {
		t.Fatalf("%s's status writes of testing = %d and of done = %d, want the entry's testing and no done", waitChild, tested, closed)
	}
	if entry := noticesOfKind(t, rig.pool, waitChild, "close-waits"); len(entry) != 1 {
		t.Fatalf("close-waits notices on %s = %+v, want the entry's one", waitChild, entry)
	}
	if notice := setBack(rig); !strings.Contains(notice.Reason, "so its checks or a person close it") {
		t.Fatalf("the set-back = %q, want it to say that the child's checks or a person close it", notice.Reason)
	}
}

// A child its owning architect's done stood in verifying closes on its checks, as any merged child
// does: the read of its checks, each with a pass, closes it, done on the record and in Dispatch.
func TestAHeldMergedChildItsArchitectsDoneStoodInVerifyingClosesOnItsChecks(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, "", phase.Admitted, stoppedBeforeItsFirstStep)
	architectsDone(rig)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
}

// A child its owning architect's done stood in verifying stays there while a check of its goal has
// no pass: the read that answers c-child with no result writes no done, and close-wait.md, which
// the stored wait renders, names the check it waits for.
func TestAHeldMergedChildItsArchitectsDoneStoodInVerifyingWaitsForACheckWithNoPass(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, "", phase.Admitted, stoppedBeforeItsFirstStep)
	architectsDone(rig)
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

// The merge alone of a child held with its task stopped moves it nowhere, as before: the child
// stays held from admitted at the status todo, its task stopped at no act, with no stored wait, no
// read of its checks and no testing written, and its architect is told the merge came outside
// merging. Only the owning architect's done stands such a child in verifying.
func TestAMergeAloneLeavesAChildHeldWithItsTaskStoppedWhereItStands(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, "", phase.Admitted, stoppedBeforeItsFirstStep)
	rig.stands(waitChild, phase.Held, "todo")
	if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != phase.Admitted || hold.Reason != record.HoldTaskStopped {
		t.Fatalf("%s's hold after its merge = %+v, want it held from admitted for its stopped task", waitChild, hold)
	}
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	for _, kind := range []string{"close_wait_publish", "close_read"} {
		if got := rig.rows(waitChild, kind); got != 0 {
			t.Fatalf("%s's %s rows after its merge = %d, want none", waitChild, kind, got)
		}
	}
	if got := rig.statusWrites(waitChild, "testing"); got != 0 {
		t.Fatalf("%s's testing status writes after its merge = %d, want none", waitChild, got)
	}
	if got := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(got) != 1 {
		t.Fatalf("pr-merged notices on %s = %+v, want one", waitChild, got)
	}
}

// The owning architect's done on a merged child held with its task stopped while another task of its
// plan is not done leaves the child held, where its tasks put it: task a, which merges and needs b,
// stays stopped, and so does b, at its implementer's step. The set-back tells the architect why the
// child stays held and names b.
//
// The fault it catches is a move into verifying that ends only the task that merges, under which the
// child, read where its tasks put it, stands held over a stored wait and a read of its checks (its
// control: stoppedMergeVerifies without its read of the plan's other tasks).
func TestAnArchitectsDoneLeavesAHeldMergedChildHeldWhileAnotherTaskIsOpen(t *testing.T) {
	t.Parallel()
	merges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskStopped}
	needed := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskStopped, place: stepPlace(1)}
	rig := heldMergedChild(t, "", phase.Implementing, merges, needed)
	architectsDone(rig)
	rig.stands(waitChild, phase.Held, "todo")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
	for _, kind := range []string{"close_wait_publish", "close_read"} {
		if got := rig.rows(waitChild, kind); got != 0 {
			t.Fatalf("%s's %s rows after the done = %d, want none", waitChild, kind, got)
		}
	}
	if notice := setBack(rig); !strings.Contains(notice.Reason, "stays held with its task stopped: its plan holds tasks that are not done: b.") {
		t.Fatalf("the set-back = %q, want it to say that the child stays held while b is not done", notice.Reason)
	}
}
