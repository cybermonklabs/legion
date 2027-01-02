package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAKeyedClaimsWorkspaceReadAsksTheLauncherOfItsPod(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: head, Count: 1}))
	keyed := claim.Token("legion-legion-legion-208-implementer")
	loc := g.spawn(testSpec(t, keyed, claim.RoleImplementer, testTree))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: keyed, Project: "legion", Tree: testTree, Issue: testTree,
		Role: claim.RoleTester, Locator: &loc})
	g.store.mu.Unlock()

	work, err := g.r.WorkspaceWork(g.ctx, testTree, keyed, nil)
	if err != nil {
		t.Fatalf("read the workspace of the claim that runs: %v", err)
	}
	if work.Head != head || work.Count != 1 {
		t.Fatalf("the workspace reading = %+v, want the launcher's %s and one commit", work, head)
	}
	var asked []shimwire.WorkspaceWork
	for _, frame := range g.sent(keyed) {
		if read, ok := frame.(shimwire.WorkspaceWork); ok {
			asked = append(asked, read)
		}
	}
	if len(asked) != 1 || asked[0].Issue != testTree {
		t.Fatalf("the launcher of the claim's pod was asked %+v, want once for %s", asked, testTree)
	}
}
