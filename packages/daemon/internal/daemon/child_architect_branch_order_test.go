package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A child's first architect start waits while its tree lingers after a person's close of the root.
// Re-admission lets that same start launch the architect without reading or writing a GitHub ref.
func TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	gh := newBranchGitHub(t, nil, branchExists)
	rig.runner.githubAPI = gh.url
	admitChildBeforeClosingTree(rig)
	wantFirstStartHeldByLinger(rig)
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
