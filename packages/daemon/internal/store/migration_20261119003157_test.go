package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// conflictReadsVersion is the version of the migration this file tests, so the tests can migrate
// through everything before it whatever lands beside it.
const conflictReadsVersion = 20261119003157

// The phase_ended rows queued before 20261119003157 are what it deletes: each tells a role its
// phase ended on a conflict, a move this release no longer makes. A row of another kind queued
// beside them stays.
func TestTheConflictReadsMigrationDeletesTheQueuedPhaseEndedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, conflictReadsVersion-1)
	queue := func(kind string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind)
		return err
	}
	count := func(kind string) int {
		t.Helper()
		var n int
		if err := store.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1`, kind).Scan(&n); err != nil {
			t.Fatalf("count the %s rows: %v", kind, err)
		}
		return n
	}
	for _, kind := range []string{"phase_ended", "phase_ended", "notice"} {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row before the migration: %v", kind, err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the conflict reads and the merge forward: %v", err)
	}
	if n := count("phase_ended"); n != 0 {
		t.Fatalf("phase_ended rows after the migration = %d, want the two queued before it deleted", n)
	}
	if n := count("notice"); n != 1 {
		t.Fatalf("notice rows after the migration = %d, want the one queued before it kept", n)
	}
	t.Logf("the migration deleted the two queued phase_ended rows and kept the notice beside them")
}

// The migration adds two nullable columns without changing existing pull request data.
func TestAPullRequestKeepsItsConflictReadAndMergeForwardFrom20261119003157(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, conflictReadsVersion-1)
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		if _, err := store.Pool().Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'root', 'accepting', 1, 'in_progress', 'A', 1)`, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Pool().Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red,
		review_seen, state, checked_head, required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved,
		conflicting_head)
		values ('LEGION-208', 'acme/widgets', 1208, 'legion/LEGION-208', 'h4', now(), '[]', '[]', 0, 0,
		 '[]', 3, 'h4-3', '', false, 0, 'open', 'h4', '[]', '', 'CONFLICTING', 'dirty', 'main', '', 'h4')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	read := func(issue string) *record.PullRequest {
		t.Helper()
		var pr *record.PullRequest
		if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pr, err = record.NewStore().PullRequestOnBranch(ctx, tx, issue, claim.IssueBranch(issue))
			return err
		}); err != nil || pr == nil {
			t.Fatalf("read the pull request of %s after 20261119003157: %+v, %v", issue, pr, err)
		}
		return pr
	}
	nulls := func(issue string) (bool, bool) {
		t.Helper()
		var conflictRead, mergeForward bool
		if err := store.Pool().QueryRow(ctx, `select conflict_read is null, merge_forward is null from pull_requests where issue = $1`,
			issue).Scan(&conflictRead, &mergeForward); err != nil {
			t.Fatalf("read whether the two columns of %s are null: %v", issue, err)
		}
		return conflictRead, mergeForward
	}

	if conflictRead, mergeForward := nulls("LEGION-208"); !conflictRead || !mergeForward {
		t.Fatalf("conflict_read null = %v and merge_forward null = %v after 20261119003157, want both null for a pull request recorded before it",
			conflictRead, mergeForward)
	}
	before := read("LEGION-208")
	if before.ConflictRead != nil {
		t.Fatalf("the pull request recorded before 20261119003157 reads a first conflict %+v, want none", before.ConflictRead)
	}
	if before.HeadSHA != "h4" || before.ConflictingHead != "h4" || before.Mergeability != record.MergeabilityConflicting ||
		before.Base != "main" || before.Generation != 3 || before.Snapshot != "h4-3" {
		t.Fatalf("the pull request recorded before 20261119003157 = head %q, conflicting %q, mergeability %q, base %q, generation %d, snapshot %q; "+
			"want what the release before wrote", before.HeadSHA, before.ConflictingHead, before.Mergeability, before.Base, before.Generation, before.Snapshot)
	}

	firstRead := time.Date(2026, 11, 19, 0, 31, 57, 0, time.UTC)
	written := record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: 1209, Branch: "legion/LEGION-209",
		Base: "main", HeadSHA: "h7", Failing: []string{}, State: record.PullRequestOpen, ConflictingHead: "h6",
		ConflictRead: &record.ConflictRead{Head: "h7", Base: "main", At: firstRead}}
	const ask = `{"head":"h6","base":"main","phase":"accepting","why":"merge-next","askedAt":"2026-11-18T23:31:57Z","landed":"h7"}`
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, written)
	}); err != nil {
		t.Fatalf("write the first conflict read: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `update pull_requests set merge_forward = $1::jsonb where issue = 'LEGION-209'`, ask); err != nil {
		t.Fatalf("store the historical ask: %v", err)
	}
	got := read("LEGION-209")
	if !reflect.DeepEqual(got.ConflictRead, written.ConflictRead) {
		t.Fatalf("first conflict read = %+v, want %+v", got.ConflictRead, written.ConflictRead)
	}

	written.ConflictRead = nil
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, written)
	}); err != nil {
		t.Fatalf("clear the first conflict read: %v", err)
	}
	if conflictRead, _ := nulls("LEGION-209"); !conflictRead {
		t.Fatal("conflict_read is not SQL null after clearing the first read")
	}
	if cleared := read("LEGION-209"); cleared.ConflictRead != nil {
		t.Fatalf("first conflict read after clearing = %+v, want none", cleared.ConflictRead)
	}
	if got := rowsAsText(t, store, `select (merge_forward = $1::jsonb)::text from pull_requests where issue = 'LEGION-209'`, ask); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("legacy ask matches the stored fixture = %q, want [true]", got)
	}
}
