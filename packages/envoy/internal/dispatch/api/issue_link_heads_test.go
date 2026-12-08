package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// An issue write that adds or removes a link to a pull request's URL leaves that pull request's
// head row unread, so the delivery reconcile's next pass reads it once and the link reaches the
// pull request's attribution, whose first source it is (delivery.Attributor.LeaveLinkedHeadsUnread).
// No GitHub event reports a link, and the reconcile reads no open row a read has stamped. A write
// that keeps the link, and one that leaves the links alone, leaves the row read. The link a person
// types under a repository's old name is stored under the new one, which is the name the row is
// keyed by.
//
// The negative control is the patch without that write: the row stays read after the link is
// added.
func TestAnIssueLinkChangeLeavesThePullRequestsHeadUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, renames := renamedRepositoryStore(t, "WIDG", "oldco/widgets", "acme/widgets")
	handler, _, _ := newTestServer(t, testServerOptions{store: database, renames: renames})
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "WIDG", "title": "Link the pull request", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key

	read := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: "7777777777777777777777777777777777777777", HeadRef: "topic",
		BaseRef: "main", State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/7", CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the pull request's head: %v", err)
	}
	unread := func() bool {
		t.Helper()
		var checked *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select checked_at from pull_request_heads where repo = 'acme/widgets' and number = 7
		`).Scan(&checked); err != nil {
			t.Fatalf("read the head's checked_at: %v", err)
		}
		return checked == nil
	}
	stamp := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			update pull_request_heads set checked_at = $1 where repo = 'acme/widgets' and number = 7
		`, read); err != nil {
			t.Fatalf("stamp the head read: %v", err)
		}
	}
	patch := func(what string, body map[string]any) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}

	patch("link the pull request under the old name", map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/oldco/widgets/pull/7"}},
	})
	if !unread() {
		t.Fatalf("the head is read after %s linked the pull request, want unread", key)
	}
	stamp()
	patch("retitle the issue", map[string]any{"title": "Link the pull request, retitled"})
	patch("keep the link beside a new one", map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/acme/widgets/pull/7"}, {"url": "https://example.com/notes"},
		},
	})
	if unread() {
		t.Fatalf("the head is unread after writes that kept the link, want it left read")
	}
	patch("remove the links", map[string]any{"external_links": []map[string]string{}})
	if !unread() {
		t.Fatalf("the head is read after %s dropped the link, want unread", key)
	}
}
