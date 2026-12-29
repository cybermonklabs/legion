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
			err := pool.QueryRow(ctx, `select legion_tree_scope($1::text[], '{}'::text[], '{}'::text[], $2::text[], $3::int[], '{}'::text[])`, tc.issues, tc.repos, tc.numbers).Scan(&roots)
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
	err = pool.QueryRow(ctx, `select legion_tree_scope($1::text[], $2::text[], $3::text[], '{}'::text[], '{}'::int[], '{}'::text[])`,
		[]string{"TEST-1"}, []string{"NOT-RECORDED"}, []string{"TREE-2", "TREE-1"}).Scan(&roots)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roots, []string{"TREE-1", "TREE-2"}) {
		t.Fatalf("resolved roots = %v, want sorted unique roots", roots)
	}
}

func TestTreeLockMigrationWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	var remaining int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_proc where proname in ('legion_tree_scope', 'legion_take_trees', 'legion_take_exclusive')`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 3 {
		t.Fatalf("functions before way back = %d, want 3", remaining)
	}
	wayBack := wayBackOf(t, 20261212082621, "the tree locks")
	if _, err := st.Pool().Exec(ctx, wayBack); err != nil {
		t.Fatalf("way back: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_proc where proname in ('legion_tree_scope', 'legion_take_trees', 'legion_take_exclusive')`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("functions after way back = %d, want none", remaining)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_proc where proname in ('legion_tree_scope', 'legion_take_trees', 'legion_take_exclusive')`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 3 {
		t.Fatalf("functions after roll forward = %d, want 3", remaining)
	}
}
