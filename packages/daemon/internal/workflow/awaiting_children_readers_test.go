package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A CI settlement on the pull request of a parent waiting in awaiting_children starts no role of
// it and tells none, its tree's architect included (dispatch://INFRA-3320 R11): no role works the
// parent while it waits. The settlement that tells the implementer and the architect of an issue
// at work (TestASettlementMovesNothingAndTellsTheThreeRoles) is the control: here it queues no
// start, and the settlement's own role messages (tellChecks) go to nobody.
func TestASettlementOnAWaitingParentStartsNoRoleAndTellsNone(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	waited := wakeAt.Add(-time.Hour)
	held := record.ChildrenWait{Start: phase.Implementing, Task: "Continue root. Issue: LEGION-208. Phase: implementing.", Since: waited,
		Reason: "the admission pass stopped the implementer's implementing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}
	seedAt(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.AwaitingChildren, Generation: wakeIssueGeneration,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1, ChildrenWait: &held, ChildrenWaitedAt: &waited}, phase.AwaitingChildren)

	rig.apply("settled", settlement("head1", "build"))

	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows after a settlement on a waiting parent = %+v, want none", starts)
	}
	if told := roleMessageTokens(t, rig.pool); len(told) != 0 {
		t.Fatalf("role messages after a settlement on a waiting parent = %v, want none: no role of it, and not its architect, is told", told)
	}
	if got := storedIssue(t, rig.pool, "LEGION-208"); got.Phase != phase.AwaitingChildren || !sameChildrenWait(got.ChildrenWait, &held) {
		t.Fatalf("the parent after the settlement = phase %s, held start %+v; want it waiting as it was", got.Phase, got.ChildrenWait)
	}
}
