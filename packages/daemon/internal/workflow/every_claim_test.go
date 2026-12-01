package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An issue can hold two stored claims of one role: `…-implementer` works the tester's step in the
// claim it started as implementer, and the tester's own claim, `…-tester`, which ran and was
// stopped, still holds its own. A walk over every claim of the issue writes one row for each
// stored claim, each naming it with its stored role, so each gets its close; rows by role reached
// the claim of the worker on the tester's step twice and left `…-tester` with none. Each role whose
// step's claim is none of those gets one row naming no claim, which reaches a claim that comes up
// after the walk. A walk that leaves out the claim the production check's own close reaches, which
// names that check's role, leaves it out by name and by role: the leave hands it the claim of the
// worker on the role's step (Engine.workerClaim), here `…-implementer`.
func TestEveryClaimWritesARowForEachStoredClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	store := record.NewStore()
	engine := New(store, Config{Project: "LEGION"}, nil)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U", LastDispatchSeq: 1}
	const keyed, fresh claim.Token = "legion-legion-legion-208-implementer", "legion-legion-legion-208-tester"
	for _, seed := range []struct {
		token claim.Token
		state string
	}{{keyed, "idle"}, {fresh, "suspended"}} {
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, 'tester', 1, '', '', $4, 0, 0, 0, 0)`, string(seed.token), issue.Tree, issue.Key, seed.state); err != nil {
			t.Fatalf("seed the claim %s: %v", seed.token, err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := store.PutIssue(ctx, tx, issue); err != nil {
			return err
		}
		return store.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: 1})
	}); err != nil {
		t.Fatalf("write the tester's phases row: %v", err)
	}
	walk := func(op record.SuperviseOp, except ...claim.Token) []everyClaimRow {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from outbox where issue = $1`, issue.Key); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return engine.everyClaim(ctx, tx, issue, op, "the issue is done", except...)
		}); err != nil {
			t.Fatalf("walk every claim of %s: %v", issue.Key, err)
		}
		var rows []everyClaimRow
		for _, request := range superviseRowsOf(t, pool, issue.Key, string(op)) {
			rows = append(rows, everyClaimRow{role: request.Role, claim: request.Claim})
		}
		return rows
	}
	others := []everyClaimRow{{role: claim.RoleArchitect}, {role: claim.RolePlanner}, {role: claim.RoleReviewer}, {role: claim.RoleMerger}}

	want := append([]everyClaimRow{{claim.RoleTester, keyed}, {claim.RoleTester, fresh}}, others...)
	if got := walk("issue_close"); !slices.Equal(got, want) {
		t.Fatalf("the issue's close wrote %+v, want %+v: one row for each stored claim, naming it, and one for each other role", got, want)
	}
	want = append([]everyClaimRow{{claim.RoleTester, fresh}}, others...)
	if got := walk("suspend", keyed); !slices.Equal(got, want) {
		t.Fatalf("the walk that leaves out the check's role wrote %+v, want %+v: the claim that role's close reaches left out, by name and by role", got, want)
	}
}
