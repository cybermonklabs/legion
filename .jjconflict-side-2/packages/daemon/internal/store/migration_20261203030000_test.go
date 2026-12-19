package store

import (
	"slices"
	"testing"
)

// mergedIntoIssueBaseVersion is the version that adds the persisted stacked merge decision.
const mergedIntoIssueBaseVersion = 20261203030000

func runTheMergedIntoIssueBaseWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	const release = "the release that records stacked merges"
	if _, err := conn.run(t, wayBackOf(t, mergedIntoIssueBaseVersion, release), ""); err != nil {
		t.Fatalf("run the way back of %s: %v", release, err)
	}
}

// The database before the upgrade holds every lower migration, including
// 20261202160500_branch_refusals. The rollback removes the stacked merge column and its
// version row, and the roll forward backfills the same decisions again.
func TestMergedIntoIssueBaseMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, mergedIntoIssueBaseVersion-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, default_branch)
		values ('ACME-0', 'ACME-0', 'ACME', 'bases', 'merging', 1, 'retro', 'A', 1, 'main'),
		('ACME-1', 'ACME-1', 'ACME', 'merges', 'merging', 1, 'retro', 'B', 1, 'main'),
		('OTHER-1', 'OTHER-1', 'OTHER', 'other project', 'merging', 1, 'retro', 'A', 1, 'main'),
		('ACME-2', 'ACME-2', 'ACME', 'unknown default', 'merging', 1, 'retro', 'C', 1, '')`)
	exec(`insert into pull_requests (issue, repo, number, branch, state, base, head_sha, head_updated_at,
		failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, review_seen)
		select issue, repo, number, branch, state, base, 'head', now(), '[]', '[]', 0, 0, '[]', 1, '', '', 0 from (values
		('ACME-0', 'ACME/widgets', 1, 'open-base', 'open', 'main'),
		('ACME-0', 'acme/widgets', 2, 'merged-base', 'merged', 'main'),
		('ACME-0', 'acme/widgets', 3, 'closed-base', 'closed', 'main'),
		('ACME-0', 'acme/widgets', 4, 'main', 'open', ''),
		('OTHER-1', 'acme/widgets', 5, 'other-project', 'open', 'main'),
		('ACME-0', 'acme/other', 6, 'other-repo', 'open', 'main'),
		('ACME-1', 'acme/widgets', 7, 'own-base', 'open', 'main'),
		('ACME-1', 'acme/widgets', 8, 'into-open', 'merged', 'open-base'),
		('ACME-1', 'acme/widgets', 9, 'into-merged', 'merged', 'merged-base'),
		('ACME-1', 'acme/widgets', 10, 'into-closed', 'merged', 'closed-base'),
		('ACME-1', 'acme/widgets', 11, 'into-default', 'merged', 'main'),
		('ACME-1', 'acme/widgets', 12, 'into-project-base', 'merged', 'release/2026-12'),
		('ACME-1', 'acme/widgets', 13, 'into-other-project', 'merged', 'other-project'),
		('ACME-1', 'acme/widgets', 14, 'into-other-repo', 'merged', 'other-repo'),
		('ACME-1', 'acme/widgets', 15, 'into-own-base', 'merged', 'own-base'),
		('ACME-1', 'acme/widgets', 16, 'into-unknown', 'merged', ''),
		('ACME-1', 'acme/widgets', 17, 'not-merged', 'open', 'open-base'),
		('ACME-2', 'acme/widgets', 18, 'no-default', 'merged', 'open-base'))
		as rows(issue, repo, number, branch, state, base)`)
	migrateAndRead := func() {
		t.Helper()
		if _, err := st.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		want := []string{"into-closed", "into-merged", "into-open"}
		if got := rowsAsText(t, st, `select branch from pull_requests where merged_into_issue_base order by branch`); !slices.Equal(got, want) {
			t.Fatalf("merges backfilled as stacked = %q, want %q", got, want)
		}
	}
	migrateAndRead()
	runTheMergedIntoIssueBaseWayBack(t, openWayBackConn(t, st))
	if got := timesRecorded(t, st, mergedIntoIssueBaseVersion); got != 0 {
		t.Fatalf("version %d rows after way back = %d, want none", mergedIntoIssueBaseVersion, got)
	}
	const column = `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'pull_requests' and column_name = 'merged_into_issue_base'`
	if got := rowsAsText(t, st, column); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("merged_into_issue_base columns after way back = %v, want none", got)
	}
	migrateAndRead()
}
