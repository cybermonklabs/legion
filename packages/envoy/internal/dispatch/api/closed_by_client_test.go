package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closed_by_client_test.go holds the access-log line of GET /api/v1/agents to what ended the
// request: a client that left while its read waited on the shared roster fetch is no fault of the
// server's and is logged 499 (accesslog.StatusClientClosed), and a listener that does not answer
// is still the 503 it always was. Production logged three such leavings as 503 on 2026-12-01
// (readRouteRoster's ctx.Done() arm and writeEnvoyError), which counted a browser that navigated
// away as a server fault beside the listener outage of the same day.

// agentsListAnswer serves GET /api/v1/agents as alice on a goroutine of its own, on ctx, with
// agent as its User-Agent, so the request's access-log line can be told from the others by it,
// and answers the channel its response arrives on. The request is built here, on the test's
// goroutine (newDispatchRequest).
func agentsListAnswer(t *testing.T, handler http.Handler, ctx context.Context, agent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/agents", nil, "alice").WithContext(ctx)
	request.Header.Set("User-Agent", agent)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

// accessLineStatus is the status an access-log line names.
var accessLineStatus = regexp.MustCompile(` status=(\d+) `)

// agentsListLine is the one access-log line of GET /api/v1/agents that logged holds for the
// request whose User-Agent is agent, failing the test when there is not exactly one, and the status
// that line names.
func agentsListLine(t *testing.T, logged *logBuffer, agent string) (line, status string) {
	t.Helper()
	var named []string
	for _, line := range routeLines(t, logged, http.MethodGet, "/api/v1/agents") {
		if strings.Contains(line, " user_agent="+agent+" ") {
			named = append(named, line)
		}
	}
	if len(named) != 1 {
		t.Fatalf("the request of %s wrote %d access-log lines, want one:\n%s", agent, len(named), logged.String())
	}
	match := accessLineStatus.FindStringSubmatch(named[0])
	if match == nil {
		t.Fatalf("the access-log line %q names no status", named[0])
	}
	return named[0], match[1]
}

// faultLines are the access-log lines logged holds whose status is a 5xx.
func faultLines(t *testing.T, logged *logBuffer) []string {
	t.Helper()
	var faults []string
	for _, line := range accessLines(t, logged) {
		if match := accessLineStatus.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[1], "5") {
			faults = append(faults, line)
		}
	}
	return faults
}

// A client that leaves GET /api/v1/agents while its read waits on the shared roster fetch is
// logged 499, and no line of the run says 5xx; another reader waiting on the same fetch still
// gets the roster once the listener answers. The listener holds its one call until the test
// releases it (heldRosterListener), and both reads wait on that one fetch before the first
// client goes (awaitRosterWaits), so the leaving read ends in readRouteRoster's wait rather than
// before it. The server's clock stands still (clocktest.Held), so no fetch bound or listener
// window ends the held call in place of the client.
func TestAnAgentsListWhoseClientLeftWhileItWaitedIsLoggedClosed(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	listenerURL, calls, release := heldRosterListener(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL, clock: clocktest.Held()})
	served.rosters.ttl = pastTheRun
	logged := captureLog(t)

	const left, waited = "client-that-left", "client-that-waited"
	leaving, leave := context.WithCancel(t.Context())
	defer leave()
	leftAnswer := agentsListAnswer(t, handler, leaving, left)
	awaitCalls(t, calls, 1)
	waitedAnswer := agentsListAnswer(t, handler, t.Context(), waited)
	awaitRosterWaits(t, served, calls, 2)

	leave()
	testwait.Receive(t, "the answer to the client that left while it waited on the roster fetch", leftAnswer)
	release()
	patient := testwait.Receive(t, "the answer to the client that waited, once the listener answered", waitedAnswer)
	if patient.Code != http.StatusOK || !strings.Contains(patient.Body.String(), `"session_id":"ses-sre"`) {
		t.Fatalf("the reader that waited on the same fetch answered %d %s, want 200 with the roster's ses-sre", patient.Code, patient.Body.String())
	}

	if line, status := agentsListLine(t, logged, left); status != strconv.Itoa(accesslog.StatusClientClosed) {
		t.Errorf("the access-log line of the client that left reads status=%s, want %d: a client's leaving is no server fault\n%s", status, accesslog.StatusClientClosed, line)
	}
	if line, status := agentsListLine(t, logged, waited); status != "200" {
		t.Errorf("the access-log line of the client that waited reads status=%s, want 200\n%s", status, line)
	}
	if faults := faultLines(t, logged); len(faults) > 0 {
		t.Errorf("a client's leaving wrote %d access-log lines of a 5xx, want none:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}

// The control of TestAnAgentsListWhoseClientLeftWhileItWaitedIsLoggedClosed: a client that stays
// while the listener does not answer is answered 503 ENVOY_UNAVAILABLE once the fetch's own bound
// (routeRosterTimeout) ends the call, and its line says 503, not 499: a listener's silence stays a
// server fault. The bound is armed on the server's clock, a fake the test moves to it once the call
// has reached the listener, as TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound does.
func TestAnAgentsListWhoseListenerTimedOutIsStillLogged503(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	fake := clocktest.New(rosterTestStart)
	listenerURL, calls, _ := heldRosterListener(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL, clock: fake})
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	logged := captureLog(t)
	bound := rosterTestStart.Add(routeRosterTimeout)

	const stayed = "client-that-stayed"
	answer := agentsListAnswer(t, handler, t.Context(), stayed)
	fake.AwaitArmedAt(t, "the roster fetch's bound", bound)
	// The bound is armed before the call leaves, so the clock moves only once the call has reached
	// the listener: moved sooner, it would end the fetch before the call was made.
	awaitCalls(t, calls, 1)
	fake.Set(bound)
	response := testwait.Receive(t, "the answer to a live client once the roster fetch's bound ran out", answer)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a live client whose listener did not answer was answered %d %s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
	if line, status := agentsListLine(t, logged, stayed); status != "503" {
		t.Errorf("the access-log line of a live client whose listener did not answer reads status=%s, want 503: the listener's silence is a server fault\n%s", status, line)
	}
}
