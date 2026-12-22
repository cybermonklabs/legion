package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// An operator tree's root has a lifecycle and claims and no issue the record holds. A fact of its
// claim writes the claim's rows, in the operator tree, so it takes that tree's key (intake.ScopeOf's
// claimScope: the trees of the issue's claims, read before the take): ClaimReady, ClaimFailed,
// ClaimLaunched and PlanGiven of the root each begin shared holding the operator tree's key and fall
// back nowhere. The control is the issue's scope alone (treelock.ForIssues): the root is not
// recorded, so each is refused at the take (LGT03) and runs again exclusive.
func TestAClaimFactOfAnOperatorTreesRootTakesTheOperatorTree(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const root = "CAPTURE-77"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	architect := claim.Token("legion-" + token + "-capture-77-architect")
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'operator')`, []any{token, root}},
		{`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures,
			prompt_failures, prompt_retires, uncertain_streak, tree_epoch) values ($3, $1, $2, $2, 'architect', 1, '', '', 'working', 0, 0, 0, 0, 1)`,
			[]any{token, root, string(architect)}},
	} {
		if _, err := pool.Exec(context.Background(), seed.sql, seed.args...); err != nil {
			t.Fatalf("seed the operator tree %s: %v", root, err)
		}
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	for _, c := range []struct {
		name string
		fact intake.Fact
	}{
		{"ready", intake.ClaimReady{Issue: root, Role: claim.RoleArchitect, Claim: architect}},
		{"failed", intake.ClaimFailed{Issue: root, Role: claim.RoleArchitect, Claim: architect}},
		{"launched", intake.ClaimLaunched{Issue: root, Claim: architect, Generation: 1}},
		{"plan", intake.PlanGiven{Issue: root, Generation: 1, GivenBy: architect}},
	} {
		before := len(fallbacks())
		if _, err := intake.ApplyFact(markHold(context.Background(), c.name), w.pool, "supervise", c.name+time.Now().Format("150405.000000"), c.fact, w.handlers...); err != nil {
			// The handlers' answer to this fixture is not judged: the test judges the scope.
			t.Logf("%s: the handlers answered %v (not judged)", c.name, err)
		}
		if got := fallbacks()[before:]; len(got) != 0 {
			t.Errorf("the %s fact of %s fell back %v, want none", c.name, root, got)
		}
		if got := takes.of(c.name); !slices.Equal(got, []string{"trees [" + root + "]"}) {
			t.Errorf("the %s fact of %s took %v, want the operator tree's key alone", c.name, root, got)
		}
	}
}
