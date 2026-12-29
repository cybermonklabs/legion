package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A child's first architect start waits while its tree is parked. Re-admission lets that same
// start launch the architect without reading or writing a GitHub ref.
//
// This test fails on main and is kept failing on purpose.
// It fails at "the lingering tree's child got an architect claim". Its helpers parkTheRoot and
// reopenTheRoot send root status moves with no actor, at a revision past the root's next one; the
// daemon applies no such move, so the root is never parked and the child's architect starts at once.
// With both made a person's moves, the moves apply, and the test still fails later: after the root's
// reopen the test expects the child at planning, and since dispatch://INFRA-3570 admission leaves a
// first-phase child in the admitted phase. dispatch://INFRA-10356 and INFRA-9179 hold the details.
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
