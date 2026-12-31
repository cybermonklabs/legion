package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	gh := newBranchGitHub(t, nil, branchExists)
	rig.runner.githubAPI = gh.url
	admitChildBeforeTheTreeStops(rig)
	wantFirstStartHeldByLinger(rig)
	if architectStartAttempts(rig) == 0 {
		t.Fatal("the outbox did not try the child's architect start while the tree was stopped")
	}
	called := len(rig.rt.Calls())
	reopenTheRoot(rig, token)
	resumeTheChild(rig)
	wantAdmittedChild(rig)
	wantSlot(rig, doorChild, true)
	if starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect); len(starts) != 1 {
		t.Fatalf("the child's architect starts after its re-admission = %+v, want one start waiting", starts)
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
