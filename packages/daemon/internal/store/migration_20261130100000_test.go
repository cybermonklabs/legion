package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestStackedCheckWaitMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261130100000
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, merge_number, merged_at)
		values ('ACME-1', 'ACME-1', 'ACME', 'root', 'done', 1, 'done', 'A', 1, 43, '2026-11-30T08:00:00Z')`)
	exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red,
		review_seen, state, checked_head, required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved)
		values ('ACME-1', 'acme/widgets', 43, 'legion/ACME-1', 'head', now(), '[]', '[]', 0, 0, '[]',
			1, '', '', false, 0, 'merged', '', '[]', '', 'MERGEABLE', '', 'legion/ACME-0', '')`)
	migrateAndRead := func() {
		t.Helper()
		if _, err := st.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var clean, indexed bool
		if err := st.Pool().QueryRow(ctx, `select merged_at is null and stacked_check_after is null and stacked_check_base = '',
			to_regclass('pull_requests_stacked_check_wait') is not null from pull_requests where issue = 'ACME-1'`).Scan(&clean, &indexed); err != nil {
			t.Fatal(err)
		}
		if !clean || !indexed {
			t.Fatalf("historical pull request has no wait or merge time: %t, wait index installed: %t, want both true", clean, indexed)
		}
	}
	migrateAndRead()
	if _, err := st.Pool().Exec(ctx, `update pull_requests set stacked_check_base = 'legion/ACME-0'`); err == nil ||
		!strings.Contains(err.Error(), "pull_requests_stacked_check_shape") {
		t.Fatalf("waiting without a time = %v, want the wait constraint to refuse it", err)
	}
	exec(`update pull_requests set merged_at = now(), stacked_check_after = now(), stacked_check_base = 'legion/ACME-0'`)
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'ACME-1', '{"kind":"pr-merged-into-base"}', 0, now(), ''),
		('notice', 'ACME-1', '{"kind":"pr-merged"}', 0, now(), ''),
		('dispatch_message', 'ACME-1', '{"kind":"pr-merged-into-base"}', 0, now(), '')`)
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(wayBack)
	const queued = `select kind || ' ' || (payload->>'kind') from outbox order by id`
	want := []string{"notice pr-merged", "dispatch_message pr-merged-into-base"}
	if got := rowsAsText(t, st, queued); !slices.Equal(got, want) {
		t.Fatalf("outbox after the way back = %q, want %q: only pr-merged-into-base notices are deleted", got, want)
	}
	var snapshotKept bool
	if err := st.Pool().QueryRow(ctx, `select merged_at = '2026-11-30T08:00:00Z' from issues where key = 'ACME-1'`).Scan(&snapshotKept); err != nil || !snapshotKept {
		t.Fatalf("issue merge time kept after the way back = %t, %v; want true, nil", snapshotKept, err)
	}
	migrateAndRead()
}
