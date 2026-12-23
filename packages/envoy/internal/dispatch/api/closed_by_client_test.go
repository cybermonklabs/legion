package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func agentsListLine(t *testing.T, logged *logBuffer, agent string) (line string, status int) {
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
	status, ok := accesslogtest.Status(named[0])
	if !ok {
		t.Fatalf("the access-log line %q names no status", named[0])
	}
	return named[0], status
}

// A client that leaves GET /api/v1/agents while its read waits on the shared roster fetch is
// logged 499, and no line of the run says 5xx; another reader waiting on the same fetch still
// gets the roster once the listener answers. The listener holds its one call until the test
// releases it (heldRosterListener), and both reads wait on that one fetch before the first
// client goes (awaitRosterWaits), so the leaving read ends in readRouteRoster's wait rather than
// before it. The server's clock stands still (clocktest.Held), so no fetch bound or listener
// window ends the held call in place of the client.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAgentsListWhoseClientLeftWhileItWaitedIsLoggedClosed(t *testing.T) {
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

	if line, status := agentsListLine(t, logged, left); status != accesslog.StatusClientClosed {
		t.Errorf("the access-log line of the client that left reads status=%d, want %d: a client's leaving is no server fault\n%s", status, accesslog.StatusClientClosed, line)
	}
	if line, status := agentsListLine(t, logged, waited); status != http.StatusOK {
		t.Errorf("the access-log line of the client that waited reads status=%d, want 200\n%s", status, line)
	}
	if faults := accesslogtest.FaultLines(logged.String()); len(faults) > 0 {
		t.Errorf("a client's leaving wrote %d access-log lines of a 5xx, want none:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}

// The control of TestAnAgentsListWhoseClientLeftWhileItWaitedIsLoggedClosed: a client that stays
// while the listener does not answer is answered 503 ENVOY_UNAVAILABLE once the fetch's own bound
// (routeRosterTimeout) ends the call, and its line says 503, not 499: a listener's silence stays a
// server fault. The bound is armed on the server's clock, a fake the test moves to it once the call
// has reached the listener, as TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound does.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAgentsListWhoseListenerTimedOutIsStillLogged503(t *testing.T) {
	fake := clocktest.New(rosterTestStart)
	listenerURL, calls, _ := heldRosterListener(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL, clock: fake})
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	logged := captureLog(t)
	bound := rosterTestStart.Add(routeRosterTimeout)

	const stayed = "client-that-stayed"
	answer := agentsListAnswer(t, handler, t.Context(), stayed)
	fake.AwaitArmedAt(t, "the roster fetch's bound", bound)
	awaitCalls(t, calls, 1)
	fake.Set(bound)
	response := testwait.Receive(t, "the answer to a live client once the roster fetch's bound ran out", answer)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a live client whose listener did not answer was answered %d %s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
	if line, status := agentsListLine(t, logged, stayed); status != http.StatusServiceUnavailable {
		t.Errorf("the access-log line of a live client whose listener did not answer reads status=%d, want 503: the listener's silence is a server fault\n%s", status, line)
	}
}
