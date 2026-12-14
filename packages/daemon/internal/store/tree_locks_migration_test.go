package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTreeScopeRefusesAnUnrecordedIssueOrPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		issues  []string
		repos   []string
		numbers []int32
	}{
		{"issue", []string{"NOT-RECORDED"}, []string{}, []int32{}},
		{"pull request", []string{}, []string{"org/repo"}, []int32{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var roots []string
			err := pool.QueryRow(ctx, `select legion_tree_scope($1::text[], '{}'::text[], '{}'::text[], $2::text[], $3::int[], '{}'::text[], '{}'::text[], '{}'::text[])`, tc.issues, tc.repos, tc.numbers).Scan(&roots)
			var pgerr *pgconn.PgError
			if !errors.As(err, &pgerr) || pgerr.Code != "LGT03" {
				t.Fatalf("unrecorded %s: %v, want LGT03", tc.name, err)
			}
		})
	}
}

func TestTreeScopeResolvesRecordedAndOptionalIssues(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-1', 'TREE-1', 'TEST', 'test', 'implementing', 1, 'in_progress', 'A', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	var roots []string
	err = pool.QueryRow(ctx, `select legion_tree_scope($1::text[], $2::text[], $3::text[], '{}'::text[], '{}'::int[], '{}'::text[], '{}'::text[], '{}'::text[])`,
		[]string{"TEST-1"}, []string{"NOT-RECORDED"}, []string{"TREE-2", "TREE-1"}).Scan(&roots)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roots, []string{"TREE-1", "TREE-2"}) {
		t.Fatalf("resolved roots = %v, want sorted unique roots", roots)
	}
}

// The way back of the head parameters (20261212173549) and then of the tree locks
// (20261212082621), run in that order as a rollback runs them, leave none of the three functions;
// the way back of the head parameters alone leaves C1's own signatures; and a migration forward
// creates all three again with the head parameters.
func TestTreeLockMigrationWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	// Each list is in byte order (collate "C"), whatever the database's collation: an ICU or libc
	// en_US collation puts legion_take_exclusive(text,text[]) before legion_take_exclusive(text).
	signatures := func() []string {
		t.Helper()
		var got []string
		if err := st.Pool().QueryRow(ctx, `select coalesce(array_agg(p.oid::regprocedure::text order by p.oid::regprocedure::text collate "C"), '{}') from pg_proc p
			where proname in ('legion_tree_scope', 'legion_take_trees', 'legion_take_exclusive', 'legion_tree_project')`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// legion_take_exclusive(text) stays for the daemons of the release before (20261213092936's header).
	withProjects := []string{
		"legion_take_exclusive(text)",
		"legion_take_exclusive(text,text[])",
		"legion_take_trees(text,text[],text[],text[],text[],integer[],text[],text[],text[],text[],text[])",
		"legion_tree_project(text)",
		"legion_tree_scope(text[],text[],text[],text[],integer[],text[],text[],text[])",
	}
	if got := signatures(); !slices.Equal(got, withProjects) {
		t.Fatalf("functions before the way back = %v, want %v", got, withProjects)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, 20261213092936, "the barriers of other projects")); err != nil {
		t.Fatalf("way back of the barriers of other projects: %v", err)
	}
	withHeads := []string{
		"legion_take_exclusive(text)",
		"legion_take_trees(text,text[],text[],text[],text[],integer[],text[],text[],text[])",
		"legion_tree_scope(text[],text[],text[],text[],integer[],text[],text[],text[])",
	}
	if got := signatures(); !slices.Equal(got, withHeads) {
		t.Fatalf("functions after the way back of the barriers of other projects = %v, want %v", got, withHeads)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, 20261212173549, "the head parameters")); err != nil {
		t.Fatalf("way back of the head parameters: %v", err)
	}
	c1 := []string{
		"legion_take_exclusive(text)",
		"legion_take_trees(text,text[],text[],text[],text[],integer[],text[])",
		"legion_tree_scope(text[],text[],text[],text[],integer[],text[])",
	}
	if got := signatures(); !slices.Equal(got, c1) {
		t.Fatalf("functions after the way back of the head parameters = %v, want %v", got, c1)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, 20261212082621, "the tree locks")); err != nil {
		t.Fatalf("way back of the tree locks: %v", err)
	}
	if got := signatures(); len(got) != 0 {
		t.Fatalf("functions after the three ways back = %v, want none", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := signatures(); !slices.Equal(got, withProjects) {
		t.Fatalf("functions after the roll forward = %v, want %v", got, withProjects)
	}
}

// A head resolves to the tree of every pull request recorded on it, the repository compared
// without case, and a head with none recorded raises LGT03.
func TestTreeScopeResolvesEveryPullRequestOnAHead(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := context.Background()
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('TEST-1', 'TREE-1', 'TEST', 'test', 'implementing', 1, 'in_progress', 'A', 1),
			('TEST-2', 'TREE-2', 'TEST', 'test', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha) values
			('TEST-1', 'Org/Repo', 7, 'fix/foo', 'a1', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', ''),
			('TEST-2', 'org/repo', 8, 'fix/foo', 'b1', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
	} {
		if _, err := pool.Exec(ctx, seed); err != nil {
			t.Fatal(err)
		}
	}
	var roots []string
	if err := pool.QueryRow(ctx, `select legion_tree_scope('{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::int[], '{}'::text[], $1::text[], $2::text[])`,
		[]string{"ORG/repo"}, []string{"fix/foo"}).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roots, []string{"TREE-1", "TREE-2"}) {
		t.Fatalf("roots of the head = %v, want both trees", roots)
	}
	err := pool.QueryRow(ctx, `select legion_tree_scope('{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::int[], '{}'::text[], $1::text[], $2::text[])`,
		[]string{"org/repo"}, []string{"fix/bar"}).Scan(&roots)
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "LGT03" {
		t.Fatalf("an unrecorded head: %v, want LGT03", err)
	}
}
