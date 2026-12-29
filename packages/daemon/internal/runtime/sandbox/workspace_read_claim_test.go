package sandbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAKeyedClaimsWorkspaceReadUsesItsOwnConnection(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	keyed := claim.Token("legion-legion-legion-208-implementer")
	conn := fake.NewConn()
	conn.SetWorkspaceWork(runtime.WorkspaceWork{Head: "abc", Count: 1})
	g.conns.Register(keyed, conn)
	loc := g.spawn(testSpec(t, keyed, claim.RoleImplementer, testTree))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: keyed, Project: "legion", Tree: testTree, Issue: testTree,
		Role: claim.RoleTester, Locator: &loc})
	g.store.mu.Unlock()

	work, err := g.r.WorkspaceWork(g.ctx, testTree, keyed, nil)
	if err != nil {
		t.Fatalf("read the workspace of the claim that runs: %v", err)
	}
	if work.Head != "abc" || work.Count != 1 {
		t.Fatalf("the workspace reading = %+v, want the shim's abc and one commit", work)
	}
	if asked := conn.WorkspaceWorkReads(); len(asked) != 1 || asked[0].Issue != testTree {
		t.Fatalf("the claim's shim was asked %+v, want once for %s", asked, testTree)
	}
}
