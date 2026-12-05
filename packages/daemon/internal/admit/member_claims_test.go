package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Admission reads the claims of the member issues of the trees it measures and no other
// (record.Store.ProjectClaims over record.TreeMember, R1 of dispatch://INFRA-7786): over a tree
// with a child the workflow runs and a done child holding retired claims, the claims its own read
// returns are the root's and the running child's, none of the done child's, and the quiet measure
// it gives from them equals the measure from every claim of the project, as main read them. The
// measure drops a non-member's claims (record.QuietTrees), so it cannot tell what was read: the
// tokens do. A read that passed the done child's key would return its claims, its measure the same.
func TestAdmissionReadsTheClaimsOfTheMemberIssuesAlone(t *testing.T) {
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, quietRoot, "U")
	putIssue(t, pool, record.Issue{Key: quietChild, Tree: quietRoot, Project: testProject, Title: quietChild,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	putIssue(t, pool, record.Issue{Key: quietDone, Tree: quietRoot, Project: testProject, Title: quietDone,
		Phase: phase.Done, Generation: 1, Status: record.DoneStatus, Rank: "W",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})

	records, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer records.Close()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		made, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	put := func(c supervise.Claim) {
		t.Helper()
		c.Project, c.TreeEpoch, c.Generation = project, 1, 1
		if err := records.PutClaim(ctx, c); err != nil {
			t.Fatalf("record the claim %s: %v", c.Token, err)
		}
	}
	members := []claim.Token{awaitingArchitect(t, quietRoot), token(quietChild, claim.RoleImplementer)}
	put(supervise.Claim{Token: members[0], Tree: quietRoot, Issue: quietRoot, Role: claim.RoleArchitect, State: supervise.StateIdle})
	put(supervise.Claim{Token: members[1], Tree: quietRoot, Issue: quietChild, Role: claim.RoleImplementer, State: supervise.StateIdle})
	put(supervise.Claim{Token: token(quietDone, claim.RoleImplementer), Tree: quietRoot, Issue: quietDone, Role: claim.RoleImplementer, State: supervise.StateRetired})
	put(supervise.Claim{Token: token(quietDone, claim.RoleTester), Tree: quietRoot, Issue: quietDone, Role: claim.RoleTester, State: supervise.StateRetired})

	var issues []record.Issue
	var measured map[string]record.TreeQuiet
	var read, everyClaim []record.TreeClaim
	now := admission.now()
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err = record.NewStore().TreeIssues(ctx, tx, quietRoot)
		if err != nil {
			t.Fatal(err)
		}
		if measured, read, err = admission.quietTrees(ctx, tx, issues, now); err != nil {
			t.Fatal(err)
		}
		// main's read: every claim of the project that names an issue.
		rows, err := tx.Query(ctx, "select token, issue, state, step_at, turn_started_at from claims where project = $1 and issue <> ''", project)
		if err != nil {
			t.Fatal(err)
		}
		everyClaim, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.TreeClaim, error) {
			var held record.TreeClaim
			var token, state string
			err := row.Scan(&token, &held.Issue, &state, nil, nil)
			held.Token, held.State = claim.Token(token), supervise.ClaimState(state)
			return held, err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	var tokens []claim.Token
	for _, c := range read {
		tokens = append(tokens, c.Token)
	}
	slices.Sort(tokens)
	want := slices.Clone(members)
	slices.Sort(want)
	if !slices.Equal(tokens, want) {
		t.Errorf("admission read the claims %v, want the member issues' %v and none of the done child %s's", tokens, want, quietDone)
	}
	if mains := record.QuietTrees(issues, everyClaim, now); mains[quietRoot] != measured[quietRoot] {
		t.Errorf("the quiet measure from the members' claims is %+v, want main's %+v", measured[quietRoot], mains[quietRoot])
	}
}
