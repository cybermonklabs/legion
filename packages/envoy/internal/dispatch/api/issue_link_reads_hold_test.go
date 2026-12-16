package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// linkReadsApplication names the pool of the server whose issue write a test holds an owed merge
// window read against.
const linkReadsApplication = "issue-link-reads"

// linkReadsURL is the pull request acme/widgets#7, which the merge window of the test's server runs
// for, as an issue's link names it, and referenceLinkURL acme/widgets#8: a URL names one issue's
// link at most (issue_external_links_url).
const (
	linkReadsURL     = "https://github.com/acme/widgets/pull/7"
	referenceLinkURL = "https://github.com/acme/widgets/pull/8"
)

// heldWindowLinkRead is a transaction shaped as the merge window's park of acme/widgets#7's link
// read: the pull request's head link read lock, then its owed link read row.
var heldWindowLinkRead = storetest.InvocationRows(
	`select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower('acme/widgets') || '#' || '7', 0))`,
	`select 1 from pull_request_link_reads where repo = 'acme/widgets' and number = 7 for update`)

// linkReadsCase is a database whose server, on a pool named linkReadsApplication, runs the merge
// window for acme/widgets and holds the project LNK, with acme/widgets#7's owed read due at
// 2000-01-01, so a holder has its row to hold. issue creates an issue of LNK titled title.
func linkReadsCase(t *testing.T) (database *store.Store, handler http.Handler, issue func(title string) string) {
	t.Helper()
	database = storetest.Open(t)
	named := storetest.InvocationStore(t, database, linkReadsApplication)
	handler, _, _ = newTestServer(t, testServerOptions{store: named, mergeWindowRepos: []string{"acme/widgets"}})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "LNK", "name": "Links"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project LNK: status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_link_reads (repo, number, generation, due_at)
		values ('acme/widgets', 7, 1, '2000-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	return database, handler, func(title string) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "LNK", "title": title, "priority": 3, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
}

// storedEventCount is how many events database holds of issue.
func storedEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// linkedAndOwed is how many times issue links linkReadsURL, and whether acme/widgets#7's read is
// owed again, past the 2000-01-01 linkReadsCase seeded.
func linkedAndOwed(t *testing.T, database *store.Store, issue string) (links int, owed bool) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from issue_external_links where issue_key = $1 and url = $2),
		(select due_at > '2000-01-01T00:00:00Z' from pull_request_link_reads where repo = 'acme/widgets' and number = 7)`,
		issue, linkReadsURL).Scan(&links, &owed); err != nil {
		t.Fatal(err)
	}
	return links, owed
}

// linkURLRequest is the issue PATCH request that links url to issue.
func linkURLRequest(t *testing.T, issue, url string) *http.Request {
	t.Helper()
	return newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"external_links": []map[string]string{{"url": url}}}, "alice")
}

// linkIssue links url to issue through the issue PATCH route on handler.
func linkIssue(t *testing.T, handler http.Handler, issue, url string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, linkURLRequest(t, issue, url))
	return response
}

// An issue write that links a pull request the merge window runs for, beside a transaction shaped
// as the window's park that holds the pull request's owed link read row for 6 s, waits for that row
// outside its transaction (Verification v30, a moved lock wait's head test): its owed read's upsert
// is a try (store.WriteBatch.QueueTry) that rolls the write back, the write waits for the row
// outside any transaction (store.Pool.WaitForRefusedTry), and runs again. From before the wait
// until the write commits, every transaction of the server's ends within 5 s, its bounded tries
// included; no transaction that waited is the one that wrote the owed read; that one began after
// the holder let go; and the write landed exactly once: its link, its owed read and as many events
// as the same write beside no holder appends.
func TestAnIssueLinkWaitsForItsOwedWindowReadOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, handler, issue := linkReadsCase(t)
	reference, held := issue("linked beside no holder"), issue("linked beside the window")
	before := storedEventCount(t, database, reference)
	if response := linkIssue(t, handler, reference, referenceLinkURL); response.Code != http.StatusOK {
		t.Fatalf("link %s: status=%d body=%s", reference, response.Code, response.Body.String())
	}
	appended := storedEventCount(t, database, reference) - before
	before = storedEventCount(t, database, held)
	storetest.RecordInvocationWrites(t, database, "pull_request_link_reads")
	response, invocation := storetest.WitnessInvocation(t, database, linkReadsApplication, heldWindowLinkRead, func(context.Context) *httptest.ResponseRecorder {
		return linkIssue(t, handler, held, linkReadsURL)
	})
	if response.Code != http.StatusOK {
		t.Fatalf("link %s beside the held row: status=%d body=%s", held, response.Code, response.Body.String())
	}
	invocation.RequireMovedWait(t)
	if links, owed := linkedAndOwed(t, database, held); links != 1 || !owed {
		t.Errorf("after the release %s holds the link %d times and the read is owed again %t; want once and true", held, links, owed)
	}
	if got := storedEventCount(t, database, held) - before; got != appended {
		t.Errorf("the write beside the held row appended %d events, want %d, what the same write appends beside no holder", got, appended)
	}
}

// The issue write whose request ends while it waits outside its transaction for the owed link read
// row a transaction shaped as the merge window's park holds answers the cancellation, leaves no
// transaction open and no lock held, and writes neither the link nor the owed read; once the holder
// let go, the same write lands.
func TestAnIssueLinkCancelledInItsWindowReadWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, handler, issue := linkReadsCase(t)
	held := issue("linked beside the window")
	request := linkURLRequest(t, held, linkReadsURL)
	storetest.CancelledInvocation(t, database, linkReadsApplication, heldWindowLinkRead, func(ctx context.Context) error {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(ctx))
		if response.Code == http.StatusOK {
			return errors.New("the cancelled link answered 200")
		}
		return ctx.Err()
	})
	if links, owed := linkedAndOwed(t, database, held); links != 0 || owed {
		t.Errorf("after the cancel %s holds the link %d times and the read is owed again %t; want none and false", held, links, owed)
	}
	if response := linkIssue(t, handler, held, linkReadsURL); response.Code != http.StatusOK {
		t.Fatalf("link %s once the holder let go: status=%d body=%s", held, response.Code, response.Body.String())
	}
	if links, owed := linkedAndOwed(t, database, held); links != 1 || !owed {
		t.Errorf("after the release %s holds the link %d times and the read is owed again %t; want once and true", held, links, owed)
	}
}
