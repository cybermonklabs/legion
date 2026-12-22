package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	treeScopeHeadsVersion  = 20261222045321
	projectBarriersVersion = 20261222045352
)

// rollBackC3TreeLocks removes the replacement triggers and signatures before a fixture rolls
// back the earlier write fence or a table that fence protects.
func rollBackC3TreeLocks(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st, wayBackOf(t, projectBarriersVersion, "the barriers of other projects"),
		wayBackOf(t, treeScopeHeadsVersion, "the head parameters"))
}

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

// Roll back C3's barriers and then its head parameters, checking the restored signatures
// at each step. Roll back the C2 fence before C1's tree locks, then migrate forward again.
func TestTreeLockMigrationWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateBeforeTreeFence(t, st)
	applyVersion(t, st, treeFenceVersion)
	applyVersion(t, st, treeScopeHeadsVersion)
	applyVersion(t, st, projectBarriersVersion)
	applyVersion(t, st, daemonRecoveriesVersion)
	ctx := context.Background()
	// Sort in byte order: some collations put the two-argument exclusive take first.
	signatures := func() []string {
		t.Helper()
		var got []string
		if err := st.Pool().QueryRow(ctx, `select coalesce(array_agg(p.oid::regprocedure::text order by p.oid::regprocedure::text collate "C"), '{}') from pg_proc p
			where proname in ('legion_tree_scope', 'legion_take_trees', 'legion_take_exclusive', 'legion_tree_project')`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	listenerFences := func(want int) {
		t.Helper()
		var got int
		if err := st.Pool().QueryRow(ctx, `select count(*) from pg_trigger
			where tgrelid = 'listener_reports'::regclass
			  and tgname in ('listener_reports_tree_fence', 'listener_reports_truncate_fence')`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("listener report fences = %d, want %d", got, want)
		}
	}
	truncateUnderFence := func(statement string) error {
		t.Helper()
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `select set_config('legion.fence', 'trees:A', true)`); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, statement)
		return err
	}
	refusesTruncate := func(statement string) {
		t.Helper()
		err := truncateUnderFence(statement)
		var pgerr *pgconn.PgError
		if !errors.As(err, &pgerr) || pgerr.Code != "LGT01" {
			t.Errorf("%s under a tree fence: %v, want LGT01", statement, err)
		}
	}
	rollBack := func(version int, what string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, wayBackOf(t, version, what)); err != nil {
			t.Fatalf("way back of %s: %v", what, err)
		}
	}
	// The one-argument exclusive take stays for daemons on the previous release.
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
	// Test a real listener table before the independent Agents A removal.
	listenerFences(0)
	if err := truncateUnderFence(`truncate listener_reports`); err != nil {
		t.Errorf("truncate listener reports under the tree locks: %v, want no listener fence", err)
	}
	refusesTruncate(`truncate issue_holds`)
	// Recovery depends on the fence function the C2 way back drops.
	rollBack(daemonRecoveriesVersion, "daemon recovery")
	rollBack(projectBarriersVersion, "the barriers of other projects")
	listenerFences(2)
	refusesTruncate(`truncate listener_reports`)
	refusesTruncate(`truncate issue_holds`)
	withHeads := []string{
		"legion_take_exclusive(text)",
		"legion_take_trees(text,text[],text[],text[],text[],integer[],text[],text[],text[])",
		"legion_tree_scope(text[],text[],text[],text[],integer[],text[],text[],text[])",
	}
	if got := signatures(); !slices.Equal(got, withHeads) {
		t.Fatalf("functions after the way back of the barriers of other projects = %v, want %v", got, withHeads)
	}
	rollBack(treeScopeHeadsVersion, "the head parameters")
	c1 := []string{
		"legion_take_exclusive(text)",
		"legion_take_trees(text,text[],text[],text[],text[],integer[],text[])",
		"legion_tree_scope(text[],text[],text[],text[],integer[],text[])",
	}
	if got := signatures(); !slices.Equal(got, c1) {
		t.Fatalf("functions after the way back of the head parameters = %v, want %v", got, c1)
	}
	rollBack(20261222035058, "the tree write fence")
	rollBack(20261212082621, "the original tree locks")
	if got := signatures(); len(got) != 0 {
		t.Fatalf("functions after the way back of the original tree locks = %v, want none", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := signatures(); !slices.Equal(got, withProjects) {
		t.Fatalf("functions after the roll forward = %v, want %v", got, withProjects)
	}
	var recoveredFences int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pg_trigger where tgrelid = 'recoveries'::regclass
		and tgname in ('recoveries_tree_fence', 'recoveries_truncate_fence')`).Scan(&recoveredFences); err != nil {
		t.Fatalf("read the restored recovery fences: %v", err)
	}
	if recoveredFences != 2 {
		t.Fatalf("roll forward restored %d recovery fences, want both the row and truncate fences", recoveredFences)
	}
	var listenerPresent bool
	if err := st.Pool().QueryRow(ctx, `select to_regclass('listener_reports') is not null`).Scan(&listenerPresent); err != nil {
		t.Fatal(err)
	}
	if listenerPresent {
		t.Error("roll forward ran the idle-release removal but left listener_reports")
	}
	refusesTruncate(`truncate issue_holds`)
}

// A head resolves to the trees of all pull requests on it, regardless of repository case.
// A head with none recorded raises LGT03.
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
			('TEST-1', 'org/repo', 7, 'fix/foo', 'a1', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', ''),
			('TEST-2', 'org/repo', 8, 'fix/foo', 'b1', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
	} {
		if _, err := pool.Exec(ctx, seed); err != nil {
			t.Fatal(err)
		}
	}
	const headScope = `select legion_tree_scope('{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::int[], '{}'::text[], $1::text[], $2::text[])`
	var roots []string
	if err := pool.QueryRow(ctx, headScope, []string{"ORG/repo"}, []string{"fix/foo"}).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roots, []string{"TREE-1", "TREE-2"}) {
		t.Fatalf("roots of the head = %v, want both trees", roots)
	}
	err := pool.QueryRow(ctx, headScope, []string{"org/repo"}, []string{"fix/bar"}).Scan(&roots)
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "LGT03" {
		t.Fatalf("an unrecorded head: %v, want LGT03", err)
	}
}

func TestCorePointHighWaterMigrationPreservesSpentIDsAndExistingRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	for _, version := range []int{20261222073043, 20261222072933} {
		if _, err := st.Pool().Exec(ctx, wayBackOf(t, version, "the spent point index and backfill")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `insert into core_obligation_tables (core, project, now, state)
		values ('workflow', 'kept', 7, '{"Table":{"LastEffect":19}}');
		insert into core_events(core, subject, key, at, source_at, effects) values
		('workflow','EARLIER-1','point:legacy:99',1,1,'[]'),
		('workflow','EARLIER-2','point:legacy:100',1,1,'[]'),
		('workflow','EARLIER-3','point:kept:200',1,1,'[]'),
		('workflow','EARLIER-3','point:legacy:bad',1,1,'[]'),
		('workflow','EARLIER-3','point:legacy:9223372036854775808',1,1,'[]'),
		('workflow','EARLIER-3','report:legacy:999',1,1,'[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		project string
		now, id int64
	}{{"legacy", 0, 100}, {"kept", 7, 19}} {
		var now, id int64
		if err := st.Pool().QueryRow(ctx, `select now, (state #>> '{Table,LastEffect}')::bigint
			from core_obligation_tables where core = 'workflow' and project = $1`, row.project).Scan(&now, &id); err != nil {
			t.Fatalf("read point state of %s: %v", row.project, err)
		}
		if now != row.now || id != row.id {
			t.Errorf("%s point state = (%d, %d), want (%d, %d)", row.project, now, id, row.now, row.id)
		}
	}
	var n int
	if err := st.Pool().QueryRow(ctx, `select count(*) from core_events where key like 'point:%'`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("spent keys after backfill = %d (%v), want all five event records", n, err)
	}
}
