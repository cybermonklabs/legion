package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldChild is the wait rig's tree, in a project that runs no production check, with its child
// LEGION-209 held from admitted with its task stopped, holding tasks, and its pull request #43 open
// on its own branch: the root stands in implementing, and the root's architect holds its claim as
// session-architect. Task a is the plan's task that merges, stopped at no act, as the owner's stop
// leaves a task that never ran, on the child's own branch, so #43 is its own pull request; any
// other task stands on legion/LEGION-209.<id>.
func heldChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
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
	return rig
}

// heldMergedChild is heldChild once #43 merged. The merge comes while the child stands held, which
// does not await its merge (awaitsMerge), so the merge moves it nowhere.
func heldMergedChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	rig := heldChild(t, tasks...)
	rig.mergeChild()
	return rig
}

// stoppedBeforeItsFirstStep is the child's one task, a, stopped before its first step went out.
var stoppedBeforeItsFirstStep = planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
	state: record.TaskStopped}

// staysHeld fails the test unless the child still stands held from admitted for its stopped task, at
// the status todo, with no row for close-wait.md, no read of its checks and no testing written:
// nothing after stood it in verifying.
func staysHeld(rig *waitRig, after string) {
	rig.t.Helper()
	rig.stands(waitChild, phase.Held, "todo")
	if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != phase.Admitted || hold.Reason != record.HoldTaskStopped {
		rig.t.Fatalf("%s's hold after %s = %+v, want it held from admitted for its stopped task", waitChild, after, hold)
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

// The merge alone of a child held with its task stopped moves it nowhere: the child stays held, its
// task stopped at no act, and its architect is told the merge came outside merging.
func TestAMergeAloneLeavesAChildHeldWithItsTaskStoppedWhereItStands(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	staysHeld(rig, "its merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if got := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(got) != 1 {
		t.Fatalf("pr-merged notices on %s = %+v, want one", waitChild, got)
	}
}
