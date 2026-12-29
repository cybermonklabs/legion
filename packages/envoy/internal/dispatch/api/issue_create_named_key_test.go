package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestANewIssueThatAHeadAlreadyNamesKeepsItsNumber creates the issue whose key the title of an open head write names. The
// create waits for that write, since the head's claims have to find the issue. A create that is stopped there takes no number.
func TestANewIssueThatAHeadAlreadyNamesKeepsItsNumber(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	first := createTestIssue(t, handler, "NAMED", "The first issue")
	if first != "NAMED-1" {
		t.Fatalf("the first issue is %s, want NAMED-1", first)
	}
	create := func() int {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "NAMED", "title": "The named issue", "force": true}, "alice").Code
	}
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Rollback(ctx)
	if err := delivery.LockPullRequestHead(ctx, open, "acme/widgets", 98); err != nil {
		t.Fatal(err)
	}
	if _, err := open.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
		values ('acme/widgets', 98, 'head-98', 'work', 'main', 'open', 'NAMED-2: the work', 'none')`); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan int, 1)
	go func() { stopped <- create() }()
	testwait.Until(t, "the create to wait for the head write, and its statement to be cancelled", func() (int, bool) {
		var cancelled int
		if err := database.Pool.QueryRow(ctx, `select count(*) filter (where pg_cancel_backend(pid)) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory' and query like '%insert into issues%'`).Scan(&cancelled); err != nil {
			t.Fatal(err)
		}
		return cancelled, cancelled > 0
	})
	if code := testwait.Receive(t, "the answer of the stopped create", stopped); code < http.StatusInternalServerError {
		t.Errorf("the stopped create answers %d, want a server error", code)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := create(); code != http.StatusCreated {
		t.Fatalf("the create after the head write answers %d, want 201", code)
	}
	if issue := readTestIssue(t, handler, "NAMED-2"); issue.Title != "The named issue" {
		t.Errorf("NAMED-2 is %q, want the issue that was stopped once", issue.Title)
	}
	testwait.Until(t, "the head to claim the issue that it named first", func() (bool, bool) {
		if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
			t.Fatal(err)
		}
		var claimed bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or('NAMED-2' = any(item_claim_issue_keys)), false) from pull_request_items where number = 98`).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		return claimed, claimed
	})
}
