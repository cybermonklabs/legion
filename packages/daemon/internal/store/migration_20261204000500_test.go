package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// stackedMergeSnapshotsVersion is the migration that clears each merge snapshot a release before
// this one wrote from a merge into another issue's branch.
const stackedMergeSnapshotsVersion = 20261204000500

// stackedMergeSnapshotsRelease names the release whose way back the migration's header carries, as
// a failure to read that block names it.
const stackedMergeSnapshotsRelease = "the release that clears stacked merge snapshots"

// runTheStackedMergeSnapshotsWayBack runs the way back of the release that clears stacked merge
// snapshots on conn, which a rollback past it runs after the ways back of the releases that
// reached main later, the launch profile's, the published controller notices', the step commits'
// (20261208143936_step_commits) and the sign-off wake's first, then the three of
// runTheClaimTokenWaysBack and the other newer releases above it, where the store holds them, and
// before the tree run's way back and the older ones below it, since a rollback runs the ways back
// newest release first.
func runTheStackedMergeSnapshotsWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	if _, err := conn.run(t, wayBackOf(t, stackedMergeSnapshotsVersion, stackedMergeSnapshotsRelease), ""); err != nil {
		t.Fatalf("run the way back of %s: %v", stackedMergeSnapshotsRelease, err)
	}
}

// A database migrated through 20261203085337_phase_step_key, below every migration Migrate then
// applies up to this one, can hold a merge snapshot that an earlier release saved from a
// merge into another issue's branch. After Migrate:
// ACME-1's snapshot (into ACME-0's branch legion/ACME-0 on the same repository and project, matched
// without case on repo) has all six snapshot columns null, its merge history reads no merge and no
// snapshot, and the start of its next change does not take legion/ACME-0 as its base. Each control
// snapshot stays unchanged: a snapshot into the default branch main (even where another issue holds
// a pull request row whose branch is main), a snapshot into a base of the project's own
// (release/2026-12), a snapshot into a branch of an issue of another project, a snapshot into the
// issue's own branch, a snapshot into a branch of another repository, and an issue whose default
// branch is empty.
func TestStackedMergeSnapshotsUpgradeClearsStackedSnapshots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, phaseStepKeyVersion)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			repo, github_repo, default_branch, dispatch_status)
		values
			('ACME-0', 'ACME-0', 'ACME', 'base', 'merging', 1, 'retro', 'A', 1, 'acme/widgets', 'acme/widgets', 'main', 'in_progress'),
			('OTHER-0', 'OTHER-0', 'OTHER', 'other project base', 'merging', 1, 'retro', 'A', 1, 'acme/widgets', 'acme/widgets', 'main', 'in_progress')`)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			repo, github_repo, default_branch, dispatch_status, next_change,
			merge_number, merge_head, merge_sha, merge_base, merge_repo, merged_at)
		values
			('ACME-1', 'ACME-1', 'ACME', 'stacked snapshot', 'done', 2, 'done', 'B', 1, 'acme/widgets', 'acme/widgets', 'main', 'done', 2,
				11, 'head-11', 'sha-11', 'legion/ACME-0', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-2', 'ACME-2', 'ACME', 'into default', 'done', 2, 'done', 'C', 1, 'acme/widgets', 'acme/widgets', 'main', 'done', 2,
				12, 'head-12', 'sha-12', 'main', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-3', 'ACME-3', 'ACME', 'into project base', 'done', 2, 'done', 'D', 1, 'acme/widgets', 'acme/widgets', 'main', 'done', 2,
				13, 'head-13', 'sha-13', 'release/2026-12', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-4', 'ACME-4', 'ACME', 'into other project', 'done', 2, 'done', 'E', 1, 'acme/widgets', 'acme/widgets', 'main', 'done', 2,
				14, 'head-14', 'sha-14', 'legion/OTHER-0', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-5', 'ACME-5', 'ACME', 'into own branch', 'done', 2, 'done', 'F', 1, 'acme/widgets', 'acme/widgets', 'main', 'done', 2,
				15, 'head-15', 'sha-15', 'legion/ACME-5', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-6', 'ACME-6', 'ACME', 'into other repo', 'done', 2, 'done', 'G', 1, 'acme/widgets', 'acme/widgets', 'main', 'done', 2,
				16, 'head-16', 'sha-16', 'legion/ACME-9', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-7', 'ACME-7', 'ACME', 'unknown default', 'done', 2, 'done', 'H', 1, 'acme/widgets', 'acme/widgets', '', 'done', 2,
				17, 'head-17', 'sha-17', 'legion/ACME-0', 'acme/widgets', '2026-12-01T00:00:00Z')`)
	exec(`insert into pull_requests (issue, repo, number, branch, state, base, head_sha, head_updated_at,
			failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, review_seen)
		select issue, repo, number, branch, state, base, 'head', now(), '[]', '[]', 0, 0, '[]', 1, '', '', 0 from (values
			('ACME-0', 'ACME/widgets', 1, 'legion/ACME-0', 'open', 'main'),
			('ACME-0', 'acme/widgets', 2, 'main', 'open', ''),
			('OTHER-0', 'acme/widgets', 3, 'legion/OTHER-0', 'open', 'main'),
			('ACME-0', 'acme/other', 4, 'legion/ACME-9', 'open', 'main'),
			('ACME-5', 'acme/widgets', 5, 'legion/ACME-5', 'open', 'main'))
		as rows(issue, repo, number, branch, state, base)`)

	const controlSnapshots = `select row(key, merge_number, merge_head, merge_sha, merge_base, merge_repo, merged_at)::text
		from issues where key in ('ACME-2', 'ACME-3', 'ACME-4', 'ACME-5', 'ACME-6', 'ACME-7') order by key`
	controlsBefore := rowsAsText(t, st, controlSnapshots)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through stacked merge snapshots: %v", err)
	}

	const clearedCols = `select row(merge_number, merge_head, merge_sha, merge_base, merge_repo, merged_at)::text
		from issues where key = 'ACME-1'`
	if got, want := rowsAsText(t, st, clearedCols), []string{"(,,,,,)"}; !slices.Equal(got, want) {
		t.Fatalf("ACME-1 snapshot columns after Migrate = %q, want %q (all six null)", got, want)
	}
	if got := rowsAsText(t, st, controlSnapshots); !slices.Equal(got, controlsBefore) {
		t.Fatalf("control snapshots after Migrate = %q, want unchanged %q", got, controlsBefore)
	}

	records := record.NewStore()
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		history, err := records.MergeHistoryOf(ctx, tx, "ACME-1")
		if err != nil {
			t.Fatalf("read merge history of ACME-1: %v", err)
		}
		if history.Evidence.Snapshot || history.Evidence.Merge != (record.Merge{}) {
			t.Errorf("ACME-1 merge history after Migrate = %+v, want no Snapshot and zero Merge", history.Evidence)
		}
		issue, err := records.Issue(ctx, tx, "ACME-1")
		if err != nil || issue == nil {
			t.Fatalf("read ACME-1: %v, %v", issue, err)
		}
		if branch := record.IssueBranchOf(*issue); branch.From != nil {
			t.Errorf("IssueBranchOf(ACME-1).From = %+v, want nil (must not take legion/ACME-0 as base)", branch.From)
		}

		controlHistory, err := records.MergeHistoryOf(ctx, tx, "ACME-2")
		if err != nil {
			t.Fatalf("read merge history of ACME-2: %v", err)
		}
		if !controlHistory.Evidence.Snapshot || controlHistory.Evidence.Merge.Base != "main" || controlHistory.Evidence.Merge.Number != 12 {
			t.Errorf("ACME-2 merge history after Migrate = %+v, want snapshot #12 into main", controlHistory.Evidence)
		}
		controlIssue, err := records.Issue(ctx, tx, "ACME-2")
		if err != nil || controlIssue == nil {
			t.Fatalf("read ACME-2: %v, %v", controlIssue, err)
		}
		if branch := record.IssueBranchOf(*controlIssue); branch.From == nil || branch.From.Base != "main" || branch.From.MergedHead != "head-12" {
			t.Errorf("IssueBranchOf(ACME-2).From = %+v, want Base=main MergedHead=head-12", branch.From)
		}
		return nil
	}); err != nil {
		t.Fatalf("read record after Migrate: %v", err)
	}
}

// The database before the migration holds every lower migration, including 20261204000400_tree_run
// and the four below it, 20261204000100_task_held to 20261204000300_delivery_branch.
// The migration clears stacked merge snapshots and leaves every control snapshot unchanged. The way
// back deletes only this migration's schema_version row (and runs again with no error), and the
// roll forward applies this migration again with the same result.
func TestStackedMergeSnapshotsMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, stackedMergeSnapshotsVersion-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, default_branch)
		values ('ACME-0', 'ACME-0', 'ACME', 'base', 'merging', 1, 'retro', 'A', 1, 'main')`)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			default_branch, merge_number, merge_head, merge_sha, merge_base, merge_repo, merged_at)
		values
			('ACME-1', 'ACME-1', 'ACME', 'stacked', 'done', 2, 'done', 'B', 1, 'main',
				11, 'head-11', 'sha-11', 'legion/ACME-0', 'acme/widgets', '2026-12-01T00:00:00Z'),
			('ACME-2', 'ACME-2', 'ACME', 'default', 'done', 2, 'done', 'C', 1, 'main',
				12, 'head-12', 'sha-12', 'main', 'acme/widgets', '2026-12-01T00:00:00Z')`)
	exec(`insert into pull_requests (issue, repo, number, branch, state, base, head_sha, head_updated_at,
			failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, review_seen)
		values ('ACME-0', 'ACME/widgets', 1, 'legion/ACME-0', 'open', 'main', 'head', now(), '[]', '[]', 0, 0, '[]', 1, '', '', 0)`)

	const snapshots = `select key || ':' || coalesce(merge_number::text, 'null') from issues where key in ('ACME-1', 'ACME-2') order by key`
	migrateAndCheck := func() {
		t.Helper()
		if _, err := st.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if got, want := rowsAsText(t, st, snapshots), []string{"ACME-1:null", "ACME-2:12"}; !slices.Equal(got, want) {
			t.Fatalf("snapshots after Migrate = %q, want %q", got, want)
		}
		if got := timesRecorded(t, st, stackedMergeSnapshotsVersion); got != 1 {
			t.Fatalf("version %d rows after Migrate = %d, want 1", stackedMergeSnapshotsVersion, got)
		}
	}

	migrateAndCheck()
	conn := openWayBackConn(t, st)
	for run := 1; run <= 2; run++ {
		runTheStackedMergeSnapshotsWayBack(t, conn)
		if got := timesRecorded(t, st, stackedMergeSnapshotsVersion); got != 0 {
			t.Fatalf("version %d rows after way back run %d = %d, want none", stackedMergeSnapshotsVersion, run, got)
		}
		if got, want := rowsAsText(t, st, snapshots), []string{"ACME-1:null", "ACME-2:12"}; !slices.Equal(got, want) {
			t.Fatalf("snapshots after way back run %d = %q, want %q", run, got, want)
		}
	}

	// Re-seed a stacked snapshot before rolling forward to verify the roll forward runs the
	// migration again and clears it with the same result.
	exec(`update issues set merge_number = 11, merge_head = 'head-11', merge_sha = 'sha-11',
		merge_base = 'legion/ACME-0', merge_repo = 'acme/widgets', merged_at = '2026-12-01T00:00:00Z'
		where key = 'ACME-1'`)
	migrateAndCheck()
}
