package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issue_list_closed_by_client_test.go holds the access-log line of an issue listing filtered by a
// judged route_status to what ended the request: a client that left while its read waited on the
// shared roster fetch is no fault of the server's and is logged 499 (accesslog.StatusClientClosed),
// and a listener that does not answer is still the 503 ENVOY_UNAVAILABLE it always was. Such a
// listing answers its own fixed 503 when the roster is not answered (readIssueListing on /api/v1,
// admitListingRoster on /api/v2), so it marks the leaving itself, as writeEnvoyError does for the
// agents list.

// judgedRouteStatusListings are the issue listings that filter by a judged route_status, each
// read over project TEST, which holds one routed issue.
var judgedRouteStatusListings = []struct{ name, target string }{
	{"GET /api/v1/issues", "/api/v1/issues?route_status=live"},
	{"GET /api/v2/issues", "/api/v2/issues?route_status=live"},
	{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/TEST/issues?route_status=live"},
}

// judgedListingAnswer serves GET target as alice on a goroutine of its own, on ctx, with agent as
// its User-Agent, so the request's access-log line can be told from the others by it, and answers
// the channel its response arrives on. The request is built here, on the test's goroutine
// (newDispatchRequest).
func judgedListingAnswer(t *testing.T, handler http.Handler, ctx context.Context, target, agent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx)
	request.Header.Set("User-Agent", agent)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

// judgedListingLine is the one access-log line logged holds for the request whose User-Agent is
// agent, failing the test when there is not exactly one.
func judgedListingLine(t *testing.T, logged *logBuffer, agent string) string {
	t.Helper()
	var named []string
	for _, line := range accessLines(t, logged) {
		if strings.Contains(line, " user_agent="+agent+" ") {
			named = append(named, line)
		}
	}
	if len(named) != 1 {
		t.Fatalf("the request of %s wrote %d access-log lines, want one:\n%s", agent, len(named), logged.String())
	}
	return named[0]
}

// requireListenerUnavailable fails the test unless response is the fixed 503 ENVOY_UNAVAILABLE a
// judged route_status listing answers when the roster is not answered; who names the client.
func requireListenerUnavailable(t *testing.T, who string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("%s was answered %d %s, want 503 ENVOY_UNAVAILABLE", who, response.Code, response.Body.String())
	}
}

// A client that leaves a listing filtered by route_status=live while its read waits on the shared
// roster fetch is still answered the 503 ENVOY_UNAVAILABLE, but its line says 499 and the run
// writes no level=ERROR line: the client's leaving is no fault of the listener's. The control is a
// second client waiting on the same fetch that stays: once the fetch's own bound
// (routeRosterTimeout) ends the call the listener never answers, it is answered the same 503 and
// its line says 503, since a listener's silence stays a server fault, and it writes no line of a
// closed request. Each row is one listing on a server of its own, over project TEST with one
// issue routed to role:sre, so each reads the roster in its judged filter. The route is written
// to the row, as seedRoutedIssues writes its routes, since a PATCH of it would read the roster
// and wait on the held listener. The listener holds its one call (heldRosterListener), and both
// reads wait on that one fetch before the first client goes (awaitRosterWaits), so the leaving
// read ends in readRouteRoster's wait rather than before it. The bound is armed on the server's
// clock, a fake that stands still until the test moves it to the bound once the leaving client
// has been answered, as TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound does.
//
//nolint:paralleltest // its rows swap the default logger (captureDebugLog, logtest.SetDefault).
func TestAJudgedRouteStatusListingWhoseClientLeftWhileItWaitedIsLoggedClosed(t *testing.T) {
	for _, listing := range judgedRouteStatusListings {
		t.Run(listing.name, func(t *testing.T) {
			fake := clocktest.New(rosterTestStart)
			listenerURL, calls, _ := heldRosterListener(t)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL, clock: fake})
			served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
			key := routedIssueKey(t, handler, "")
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:sre' where key = $1`, key); err != nil {
				t.Fatalf("route %s to role:sre: %v", key, err)
			}
			logged := captureDebugLog(t)
			bound := rosterTestStart.Add(routeRosterTimeout)

			const left, stayed = "client-that-left", "client-that-stayed"
			leaving, leave := context.WithCancel(t.Context())
			defer leave()
			leftAnswer := judgedListingAnswer(t, handler, leaving, listing.target, left)
			fake.AwaitArmedAt(t, "the roster fetch's bound", bound)
			awaitCalls(t, calls, 1)
			stayedAnswer := judgedListingAnswer(t, handler, t.Context(), listing.target, stayed)
			awaitRosterWaits(t, served, calls, 2)

			leave()
			requireListenerUnavailable(t, "the client that left while it waited on the roster fetch",
				testwait.Receive(t, "the answer to the client that left while it waited on the roster fetch", leftAnswer))
			if line := judgedListingLine(t, logged, left); !strings.Contains(line, fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)) {
				t.Errorf("the access-log line of the client that left reads %s, want status=%d: a client's leaving is no server fault", line, accesslog.StatusClientClosed)
			}
			if closed := strings.Count(logged.String(), closedByClientLine); closed != 1 {
				t.Errorf("the client that left wrote %d lines of a closed request, want 1:\n%s", closed, logged.String())
			}
			if failures := errorLines(logged); len(failures) > 0 {
				t.Errorf("a client's leaving wrote %d level=ERROR lines, want none:\n%s", len(failures), strings.Join(failures, "\n"))
			}

			fake.Set(bound)
			requireListenerUnavailable(t, "the client that stayed while the listener did not answer",
				testwait.Receive(t, "the answer to the client that stayed once the roster fetch's bound ran out", stayedAnswer))
			if line := judgedListingLine(t, logged, stayed); !strings.Contains(line, fmt.Sprintf(" status=%d ", http.StatusServiceUnavailable)) {
				t.Errorf("the access-log line of the client that stayed reads %s, want status=%d: the listener's silence is a server fault", line, http.StatusServiceUnavailable)
			}
			if closed := strings.Count(logged.String(), closedByClientLine); closed != 1 {
				t.Errorf("the run wrote %d lines of a closed request, want only the 1 of the client that left:\n%s", closed, logged.String())
			}
		})
	}
}
