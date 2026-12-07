package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// sessionLookupTable is the table a session cookie's caller is looked up in: the cookie names a
// login and the generation it was issued at, and the identity reads that login's current
// generation there (identity.CookieIdentity, through store.PgSessionStore's
// CurrentSessionGeneration: `select generation from user_sessions where login = $1`). Nothing
// else a read of asks sends reads it, so each statement that names it is one lookup of the caller.
const sessionLookupTable = "user_sessions"

// sessionLookups counts the statements that read sessionLookupTable.
func sessionLookups(statements []string) int {
	lookups := 0
	for _, statement := range statements {
		if strings.Contains(statement, sessionLookupTable) {
			lookups++
		}
	}
	return lookups
}

// Each list of asks, GET /api/v2/asks, GET /api/v2/issues/{key}/asks and GET
// /api/v2/artifacts/{id}/asks, looks its caller up once a request: the route resolves the caller at
// its gate and reads the rows as that caller (completeAsksV2), rather than resolve it a second time
// for the rows. The caller signs in with a session cookie, as a person at the dashboard does, and
// its identity reads the session on the pool the counter traces (shotSignIn), so each lookup is one
// of the request's own statements; the round-trip tests of the issue read resolve their caller on
// the untraced pool instead (tracedIssueReadOptions). The document is named by its whole id, which
// the prefix layer resolves no caller for (resolveIDPrefixes). Each read's whole count is logged
// beside its lookups.
func TestEachAskListLooksItsCallerUpOnceARequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	cookies, cookie := shotSignIn(t, database, traced)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: traced, identity: cookies})
	asPerson := asShotPerson(t, handler, cookie)
	issue := createInteractionIssue(t, asPerson, "ASKLOOK", "The asked issue", "A spec.\n")
	if opened := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way first?", "actor": sessionActor(),
	}); opened.Code != http.StatusCreated {
		t.Fatalf("open the issue's ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	// GET /api/v2/artifacts/{id}/asks lists a project document's asks alone: an issue's document
	// is refused 400 ARTIFACT_LINKED.
	document := createProjectDocument(t, asPerson, "ASKLOOK", "Runbook", "# Runbook\n")
	if opened := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which step first?", "actor": sessionActor(),
	}); opened.Code != http.StatusCreated {
		t.Fatalf("open the document's ask: status=%d body=%s", opened.Code, opened.Body.String())
	}

	for _, read := range []struct {
		route, target string
		// asks is how many asks the read lists, and which they are.
		asks  int
		which string
	}{
		{route: "GET /api/v2/asks", target: "/api/v2/asks", asks: 2, which: "both open asks, the issue's and the document's"},
		{route: "GET /api/v2/issues/{key}/asks", target: "/api/v2/issues/" + issue.Key + "/asks", asks: 1, which: "the ask opened on " + issue.Key},
		{route: "GET /api/v2/artifacts/{id}/asks", target: "/api/v2/artifacts/" + document.ID + "/asks", asks: 1, which: "the ask opened on the document"},
	} {
		t.Run(read.route, func(t *testing.T) {
			counter.takeBatched()
			ctx := context.WithValue(context.Background(), countedRead{}, true)
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, read.target, nil)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			// Work the read detached runs on a context of the request's, so its statements are
			// the read's own: they are counted once it has ended.
			served.detached.wait()
			trips, batched := counter.takeBatched()
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", read.route, response.Code, response.Body.String())
			}
			if total := decodeBody[struct {
				Total int `json:"total"`
			}](t, response).Total; total != read.asks {
				t.Fatalf("%s listed %d asks, want %d, %s: %s", read.route, total, read.asks, read.which, response.Body.String())
			}
			// A batch is one round trip of the statements it holds (roundTrips), so the
			// statements are the round trips but each batch, and every statement a batch held.
			statements := len(batched)
			for _, trip := range trips {
				if !strings.HasPrefix(trip, "batch of ") {
					statements++
				}
			}
			lookups := sessionLookups(trips) + sessionLookups(batched)
			t.Logf("%s sent %d statements in %d round trips, %d of them a lookup of its caller's session",
				read.route, statements, len(trips), lookups)
			if lookups != 1 {
				t.Errorf("%s looked its caller's session up %d times, want once:\n%s",
					read.route, lookups, strings.Join(roundTripLines(trips), "\n"))
			}
		})
	}
}
