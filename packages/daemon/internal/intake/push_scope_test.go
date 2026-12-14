package intake

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// LEGION's daemon's push to legion/BET-1, the branch of BET's issue BET-1, under its production
// scope (ScopeOf): where the record holds BET's pull request on that branch, the push writes it
// (workflow's pushedTo, whose ownPullRequest reads no project), so it holds BET-1's tree and BET's
// barrier; where the record holds no pull request on the branch, it holds no tree, and LEGION's
// barrier alone, since the scope leaves another project's issue out (OwnProjectOnly). Control: the
// scope without its heads, ForOwnIssueIfRecorded alone, holds no tree of BET though the push writes
// BET's pull request (review of #9298, finding 11).
func TestAPushToAnotherProjectsIssueBranchHoldsTheTreesOfThePullRequestsOnIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		recorded        bool
		roots, barriers []string
	}{
		{"BET's pull request recorded on the branch", true, []string{"BET-1"}, []string{"BET", "LEGION"}},
		{"no pull request recorded on the branch", false, []string{}, []string{"LEGION"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, err := testpg.OpenStore(context.Background(), testpg.Clone(t, "legion_intake_test"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			st.Pool().UseProject("LEGION")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('BET-1', 'BET-1', 'BET', 'a root of BET', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
				t.Fatal(err)
			}
			if tc.recorded {
				if _, err := st.Pool().Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
					failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
					values ('BET-1', 'acme/widgets', 7, 'legion/BET-1', 'a1', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`); err != nil {
					t.Fatal(err)
				}
			}
			push := Push{Repo: "acme/widgets", Branch: "legion/BET-1", Before: "a1", After: "b2"}
			var roots, barriers []string
			if err := store.TransactScoped(ctx, st.Pool(), "LEGION's push to legion/BET-1", ScopeOf(push), func(ctx context.Context, tx pgx.Tx) error {
				if err := tx.QueryRow(ctx, `select coalesce(array_agg(r.name order by r.name), '{}') from pg_locks l
					join unnest(array['BET-1']) r(name) on l.objid::int = hashtext('tree/' || r.name)
					where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.classid = 1208003 and l.granted`).Scan(&roots); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select coalesce(array_agg(p.name order by p.name), '{}') from pg_locks l
					join unnest(array['BET', 'LEGION']) p(name) on l.objid::int = hashtext(p.name)
					where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.classid = 1208004 and l.granted`).Scan(&barriers)
			}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(roots, tc.roots) || !slices.Equal(barriers, tc.barriers) {
				t.Fatalf("the push held the trees %v and the barriers of %v, want the trees %v and the barriers of %v", roots, barriers, tc.roots, tc.barriers)
			}
		})
	}
}
