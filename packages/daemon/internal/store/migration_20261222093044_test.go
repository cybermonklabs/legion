package store

import (
	"slices"
	"testing"
)

const baseMergeWaitsVersion = 20261222093044
const baseMergeWaitsRelease = "the release that keeps base merge waits"

func TestTheBaseMergeWaitWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	const version = baseMergeWaitsVersion
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	if shape := columnShape(t, st, "pull_request_base_merge_waits", "base_number"); shape != "" {
		t.Fatalf("the wait table exists before the migration: %s", shape)
	}
	execAll(t, st, branchStartIssue, `insert into pull_requests
		(issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts,
		 check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
		 required_workflows, required_workflows_head, mergeability, merge_state, base)
		values ('LEGION-208', 'acme/widgets', 12, 'legion/LEGION-208', 'head', now(), '[]', '[]', 0, 0, '[]',
		  3, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE', 'clean', 'main')`)
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("applied %d migrations, want only the base merge wait migration", applied)
	}
	if columnShape(t, st, "pull_request_base_merge_waits", "notified") == "" {
		t.Fatal("the migration did not create the wait table with a notified marker")
	}
	if got := rowsAsText(t, st, `select (created_at is null)::text from pull_requests where repo = 'acme/widgets' and number = 12`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("legacy pull request without a creation clock = %v, want one row with NULL", got)
	}
	after := schemaShape(t, st)
	undo := wayBackOf(t, version, baseMergeWaitsRelease)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, st, undo)
		if got := timesRecorded(t, st, version); got != 0 {
			t.Fatalf("the version still has %d rows after way back run %d", got, pass)
		}
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Fatalf("the way back changed the release before's schema: extra %q; missing %q", extra, missing)
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want one", applied)
	}
	if got := schemaShape(t, st); !slices.Equal(got, after) {
		extra, missing := shapeDiff(got, after)
		t.Fatalf("the roll forward changed the first migration's schema: extra %q; missing %q", extra, missing)
	}
}
