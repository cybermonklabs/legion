package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// A child's first architect start waits while its tree is parked. Re-admission lets that same
// start launch the architect without reading or writing a GitHub ref.
//
// This test fails on main and is kept failing on purpose.
// It fails at "the lingering tree's child got an architect claim". Its helpers parkTheRoot and
// reopenTheRoot send root status moves with no actor and no StatusChanged mark, so the rig does not
// deliver them through the task issue queue, and the daemon applies neither: the root stays
// in_progress at its first revision, is never parked, and the child's architect starts at once.
// Making them a person's moves is no repair: a person's backlog of the root is a stop that reaches
// the child, and the child then stays held after the root's reopen until its own todo, as
// TestAPersonsStopOfTheParentHoldsAChildItsArchitectParkedUntilTheChildsOwnTodo checks. The test
// needs a park that lets the tree linger with no stop of the child. It also expects the child at
// planning after the reopen, but since dispatch://INFRA-3570 admission leaves a first-phase child in
// the admitted phase. dispatch://INFRA-10356 and INFRA-9179 hold the details.
// That run with a person's moves (scratch ref 493aaf00) did not include this test, so its next
// failure is not known.
func TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	gh := newBranchGitHub(t, nil, branchExists)
	rig.runner.githubAPI = gh.url
	parkTheRootBeforeTheChildsRowsRun(rig)
	if architectStartAttempts(rig) == 0 {
		t.Fatal("the outbox did not try the child's architect start while the tree was parked")
	}
	parked := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
	called := len(rig.rt.Calls())
	reopenTheRoot(rig)
	reopened := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
	if len(parked) != 1 || len(reopened) != 1 || reopened[0].row.ID != parked[0].row.ID {
		t.Fatalf("the child's architect starts after re-admission = %+v, want the one start that waited: %+v", reopened, parked)
	}
	wantTheWaitingStartToAct(rig, token, called)

	if got := gh.created(); len(got) != 0 {
		t.Fatalf("GitHub saw ref creation requests %+v, want none during re-admission", got)
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.refReads != 0 {
		t.Fatalf("GitHub saw %d ref reads, want none during re-admission", gh.refReads)
	}
}
