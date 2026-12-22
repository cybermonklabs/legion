package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheLastEventIDFollowsAResetOfTheEventLog holds the /api/v2 issue list's last_event_id and
// changed_after to a reset of the event log, `truncate events restart identity cascade`, as the
// tests and the browser seeds reset it (D/events/reset_test.go, e2e/seed.ts), through GET
// /api/v2/issues: after the reset every item reads last_event_id null and changed_after=0 answers
// nothing; after the new log's first event (id 1) changed_after=0 answers its issue at
// last_event_id 1; and a delete of an issue's newest event moves its value to the event before it.
// Each row's server starts after the reset, so its horizon is the new log's.
//
// The control is a build without the truncate trigger (events_issue_last_event_truncate), which
// the row drops in its own database: the issue keeps its row at the old log's id, which stands
// above the new log's horizon, so changed_after=0 leaves it out after the new event and the row's
// reads fail.
//
// Base verdict: fails at the base commit (changed_after is 400 QUERY_KEY_UNKNOWN, and no item
// carries last_event_id).
func TestTheLastEventIDFollowsAResetOfTheEventLog(t *testing.T) {
	t.Parallel()

	// resetLog writes P01-1 and P01-2 with five events between them, then resets the log, with the
	// truncate trigger dropped first where withoutTruncateTrigger says so, and answers the newest id
	// of the old log.
	resetLog := func(t *testing.T, withoutTruncateTrigger bool) (*store.Store, *changedAfterFixture, int64) {
		t.Helper()
		ctx := t.Context()
		database := storetest.Open(t)
		fixture := &changedAfterFixture{t: t, database: database}
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('P01', 'Reset rows', 'alice', 10)`); err != nil {
			t.Fatalf("write the project: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			select 'P01-' || n, 'P01', n, 'Reset row issue ' || n, 'todo', '{"kind":"user","id":"alice"}'::jsonb, lpad(n::text, 8, '0')
			from generate_series(1, 2) as n
		`); err != nil {
			t.Fatalf("write the issues: %v", err)
		}
		fixture.change("P01-1", "P01-2")
		fixture.change("P01-2", "P01-1")
		old := fixture.change("P01-1")["P01-1"]
		if withoutTruncateTrigger {
			if _, err := database.Pool.Exec(ctx, `drop trigger events_issue_last_event_truncate on events`); err != nil {
				t.Fatalf("drop the truncate trigger: %v", err)
			}
		}
		if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
			t.Fatalf("reset the event log: %v", err)
		}
		// The issues' own seq stays at the old log's, so the new log's events go on from it.
		return database, fixture, old
	}
	serve := func(t *testing.T, database *store.Store) func(target string) *v2IssueListPageReader {
		t.Helper()
		handler, _, _ := newTestServer(t, testServerOptions{store: database, clock: clocktest.Held(), settle: pastTheRun})
		return func(target string) *v2IssueListPageReader {
			return &v2IssueListPageReader{t: t, response: dispatchRequest(t, underTheSharedWait(t, "GET "+target, handler), http.MethodGet, target, nil, "alice")}
		}
	}
	both := "/api/v2/issues?" + url.Values{"key": {"P01-1", "P01-2"}}.Encode()

	t.Run("the triggers", func(t *testing.T) {
		t.Parallel()
		database, fixture, old := resetLog(t, false)
		read := serve(t, database)

		for _, item := range read(both).page().Items {
			if item.LastEventID != nil {
				t.Fatalf("after the reset %s reads last_event_id %d, want null (the old log's newest was %d)", item.Key, *item.LastEventID, old)
			}
		}
		if page := read("/api/v2/issues?changed_after=0").changed(); len(page.Items) != 0 || !page.ChangedComplete {
			t.Fatalf("after the reset changed_after=0 answered %v changed_complete=%v, want nothing and true", page.keys(), page.ChangedComplete)
		}

		first := fixture.change("P01-1")["P01-1"]
		if first != 1 {
			t.Fatalf("the new log's first event has id %d, want 1", first)
		}
		page := read("/api/v2/issues?changed_after=0").changed()
		if !slices.Equal(page.keys(), []string{"P01-1"}) || *page.Items[0].LastEventID != 1 {
			t.Fatalf("after the new log's first event changed_after=0 answered %s, want P01-1 at last_event_id 1", changedItemsText(page))
		}

		fixture.change("P01-2")
		newest := fixture.change("P01-1")["P01-1"]
		if _, err := database.Pool.Exec(t.Context(), `delete from events where id = $1`, newest); err != nil {
			t.Fatalf("delete P01-1's newest event %d: %v", newest, err)
		}
		for _, item := range read(both).page().Items {
			if item.Key == "P01-1" && (item.LastEventID == nil || *item.LastEventID != first) {
				t.Fatalf("after the delete of its newest event %d, P01-1 reads last_event_id %v, want the event before it, %d", newest, item.LastEventID, first)
			}
		}
		if page := read("/api/v2/issues?changed_after=0").changed(); !slices.Equal(page.keys(), []string{"P01-1", "P01-2"}) {
			t.Fatalf("after the delete changed_after=0 answered %s, want P01-1 at %d, then P01-2", changedItemsText(page), first)
		}
	})

	t.Run("control: a build without the truncate trigger", func(t *testing.T) {
		t.Parallel()
		database, fixture, old := resetLog(t, true)
		read := serve(t, database)

		stale := false
		for _, item := range read(both).page().Items {
			stale = stale || (item.Key == "P01-1" && item.LastEventID != nil && *item.LastEventID == old)
		}
		if !stale {
			t.Fatalf("control: without the truncate trigger P01-1 should keep the old log's id %d after the reset, so the control proves nothing", old)
		}
		if first := fixture.change("P01-1")["P01-1"]; first != 1 {
			t.Fatalf("control: the new log's first event has id %d, want 1", first)
		}
		page := read("/api/v2/issues?changed_after=0").changed()
		if slices.Contains(page.keys(), "P01-1") {
			t.Fatalf("control: changed_after=0 answered %s; without the truncate trigger P01-1 keeps %d, above the new log's horizon, and should be left out", changedItemsText(page), old)
		}
		t.Logf("control confirmed: without the truncate trigger changed_after=0 answers %s after the new event, leaving P01-1 (still at the old log's %d) out, so the row fails",
			changedItemsText(page), old)
	})
}

// v2IssueListPageReader decodes one answer of the /api/v2 issue list as the page it is.
type v2IssueListPageReader struct {
	t        *testing.T
	response *httptest.ResponseRecorder
}

// page decodes the answer as a plain page.
func (r *v2IssueListPageReader) page() v2IssueListTestPage {
	r.t.Helper()
	if r.response.Code != http.StatusOK {
		r.t.Fatalf("status=%d body=%s", r.response.Code, r.response.Body.String())
	}
	return decodeV2IssueListPage(r.t, r.response)
}

// changed decodes the answer as a changed_after page.
func (r *v2IssueListPageReader) changed() v2ChangedAfterTestPage {
	r.t.Helper()
	return decodeChangedAfterPage(r.t, r.response)
}

// changedItemsText is a changed_after page's items as a failure prints them: each key at its
// last_event_id.
func changedItemsText(page v2ChangedAfterTestPage) string {
	text := "["
	for i, item := range page.Items {
		if i > 0 {
			text += " "
		}
		text += fmt.Sprintf("%s@%d", item.Key, *item.LastEventID)
	}
	return text + "]"
}
