package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A child's first architect start waits while its tree is parked. Re-admission lets that same
// start launch the architect without reading or writing a GitHub ref.
//
// Red on main, and left red on purpose: dispatch://INFRA-9179. Two faults hold it. Its own
// fixture parks and reopens the root with status moves that have no actor and skip a revision,
// so nothing applies them. Made a person's moves, they apply, and the test still walls after
// the root's reopen, where it wants the child at planning: since dispatch://INFRA-3570 an
// admitted child is written in_progress with no phase move.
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
