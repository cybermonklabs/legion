package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestANewIssueThatAHeadAlreadyNamesKeepsItsNumber creates the issue whose key the title of an open head write names. The
// create waits for that write, since the head's claims have to find the issue. One that waits too long takes no number.
func TestANewIssueThatAHeadAlreadyNamesKeepsItsNumber(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	first := createTestIssue(t, handler, "NAMED", "The first issue")
	if first != "NAMED-1" {
		t.Fatalf("the first issue is %s, want NAMED-1", first)
	}
	type written struct{ Next, Issues, Documents, Events int }
	stored := func() (rows written) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select next_number, (select count(*) from issues where project_key = 'NAMED'),
				(select count(*) from artifacts where issue_key like 'NAMED-%'), (select count(*) from events where issue_key like 'NAMED-%')
			from projects where key = 'NAMED'`).Scan(&rows.Next, &rows.Issues, &rows.Documents, &rows.Events); err != nil {
			t.Fatal(err)
		}
		return rows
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
	const key = "named-create"
	body := map[string]any{"project": "NAMED", "title": "The named issue", "force": true}
	before, began := stored(), time.Now()
	refused := keyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", key)
	took := time.Since(began)
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("the create beside the open head write answers %d %s, want 503 TRANSACTION_TIMEOUT", refused.Code, refused.Body.String())
	}
	if took < store.SaveLockWait || took > store.SaveLockWait+2*time.Second {
		t.Errorf("the create waited %s, want %s and the request's own work", took, store.SaveLockWait)
	}
	if after := stored(); after != before {
		t.Errorf("the refused create left %+v, want %+v as before it", after, before)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if again := keyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", key); again.Code != http.StatusCreated {
		t.Fatalf("the create sent again under its key answers %d %s, want 201", again.Code, again.Body.String())
	}
	if issue := readTestIssue(t, handler, "NAMED-2"); issue.Title != "The named issue" {
		t.Errorf("NAMED-2 is %q, want the issue that was refused once", issue.Title)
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
