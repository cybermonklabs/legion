package sandbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// retiredElsewhere is 10,000 retired claims of other issues and trees of the rig's project: "the
// fixture" a read of the runtime's must not walk (R1 of dispatch://INFRA-7786).
func retiredElsewhere() []supervise.Claim {
	roles := []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	claims := make([]supervise.Claim, 0, 10000)
	for n := range 10000 {
		issue := fmt.Sprintf("LEGION-%d", 1000+n/5)
		claims = append(claims, supervise.Claim{
			Token: claim.Token(fmt.Sprintf("legion-legion-legion-%d-%s", 1000+n/5, roles[n%5])), Project: testProject,
			Tree: fmt.Sprintf("LEGION-%d", 1000+n/20*4), Issue: issue, Role: roles[n%5], State: supervise.StateRetired,
		})
	}
	return claims
}

// A workspace read of the running pod's role reads that one claim by the token it derives from the
// role (ReadClaim), and no other claims, among 10,000 retired claims of other issues, reaches the
// process through the claim's stored locator and answers the shim's reading, as on main.
func TestTheRunningRoleReadsOnlyItsToken(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	g.store.mu.Lock()
	g.store.claims = append(retiredElsewhere(), supervise.Claim{
		Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc,
	})
	g.store.mu.Unlock()
	conn := fake.NewConn()
	want := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Changed: true, Commits: []string{strings.Repeat("b", 40)}, Count: 1}
	conn.SetWorkspaceWork(want)
	g.conns.Register(workerToken, conn)
	g.store.claimsReads()
	got, err := g.r.WorkspaceWork(g.ctx, testTree, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.Count != want.Count {
		t.Errorf("WorkspaceWork = %+v, want the shim's reading %+v", got, want)
	}
	if reads := g.store.claimsReads(); !slices.Equal(reads, []string{"ReadClaim(" + string(workerToken) + ")"}) {
		t.Errorf("the workspace read made the claims reads %q, want one ReadClaim of %s", reads, workerToken)
	}
}

// The minute refresh of the GitHub credentials reads the stored claims of the issues of the issue
// pods it refreshes alone, and no claim of the controller; a build reads its one issue's. Among
// 10,000 retired claims of other issues, the recorded reads name only those issues.
func TestTheGitHubRefreshReadsOnlyTheClaimsOfItsPodsIssues(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, retiredElsewhere()...)
	g.store.mu.Unlock()
	g.store.claimsReads()
	g.spawn(workerSpec(t))
	for _, read := range g.store.claimsReads() {
		if strings.HasPrefix(read, "IssuesClaims(") && read != "IssuesClaims("+testProject+", "+testTree+")" {
			t.Errorf("the build read %q, want the claims of its own issue %s alone", read, testTree)
		}
	}
	g.r.refreshGitHubCredentials(g.ctx)
	reads := g.store.claimsReads()
	if !slices.Equal(reads, []string{"IssuesClaims(" + testProject + ", " + testTree + ")"}) {
		t.Errorf("the refresh made the claims reads %q, want the claims of its one issue pod's issue %s alone", reads, testTree)
	}
}
