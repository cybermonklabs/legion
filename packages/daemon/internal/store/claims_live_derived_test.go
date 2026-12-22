package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim is live when it runs or failed, when its issue stands in the workflow (a backlogged issue
// among them), or when it is of no issue (the project's controller): what the desired state can
// still want of it. A queued claim of an issue out of the workflow — done, in triage or in the
// icebox — is over, and no live read names it, whatever its tree. The live reads are the project's
// (LiveClaims) and one tree's (TreeLiveClaims).
//
// The control is a queued claim of the done issue moved back to todo, as a reopen moves it: the
// same row is live again with nothing of the claim written.
func TestALiveReadNamesTheClaimsTheDesiredStateCanStillWant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'a child in backlog', 'implementing', 1, 'backlog', 'B', 1),
		('LEGION-3', 'LEGION-1', 'LEGION', 'a closed child', 'done', 1, 'done', 'C', 1),
		('LEGION-4', 'LEGION-1', 'LEGION', 'a closed child that failed', 'done', 1, 'done', 'D', 1),
		('LEGION-5', 'LEGION-1', 'LEGION', 'a child in the icebox', 'implementing', 1, 'icebox', 'E', 1)`)
	put := func(issue string, role claim.Role, state supervise.ClaimState) claim.Token {
		t.Helper()
		token, err := claim.NewToken("legion", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: role,
			Generation: 1, State: state, Session: "ses-" + string(token)}); err != nil {
			t.Fatalf("seed the %s claim of %s: %v", state, issue, err)
		}
		return token
	}
	root := put("LEGION-1", claim.RoleArchitect, supervise.StateQueued)
	backlogged := put("LEGION-2", claim.RoleImplementer, supervise.StateQueued)
	closed := put("LEGION-3", claim.RoleImplementer, supervise.StateQueued)
	failed := put("LEGION-4", claim.RoleImplementer, supervise.StateFailed)
	iced := put("LEGION-5", claim.RoleImplementer, supervise.StateQueued)
	working := put("LEGION-3", claim.RoleTester, supervise.StateWorking)
	controller := claim.ControllerToken("legion")
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: controller, Project: "legion", Role: claim.RoleController, Generation: 1,
		State: supervise.StateQueued, Session: "ses-controller"}); err != nil {
		t.Fatalf("seed the queued controller: %v", err)
	}

	tokensOf := func(claims []supervise.Claim) []claim.Token {
		tokens := make([]claim.Token, 0, len(claims))
		for _, c := range claims {
			tokens = append(tokens, c.Token)
		}
		slices.Sort(tokens)
		return tokens
	}
	want := []claim.Token{root, backlogged, failed, working, controller}
	slices.Sort(want)
	project, err := st.LiveClaims(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	if got := tokensOf(project); !slices.Equal(got, want) {
		t.Errorf("the project's live claims = %v, want %v: not %s nor %s, queued claims of issues out of the workflow", got, want, closed, iced)
	}
	tree, err := st.TreeLiveClaims(ctx, "legion", "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	wantTree := slices.DeleteFunc(slices.Clone(want), func(token claim.Token) bool { return token == controller })
	if got := tokensOf(tree); !slices.Equal(got, wantTree) {
		t.Errorf("the tree's live claims = %v, want %v", got, wantTree)
	}

	execAll(t, st, `update issues set status = 'todo' where key = 'LEGION-3'`)
	reopened, err := st.LiveClaims(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tokensOf(reopened), closed) {
		t.Errorf("the project's live claims after LEGION-3's reopen = %v, want %s among them", tokensOf(reopened), closed)
	}
}
