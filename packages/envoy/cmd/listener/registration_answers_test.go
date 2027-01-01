package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
)

func loopbackRequest(method, path, body string, edits ...func(*http.Request)) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, edit := range edits {
		edit(request)
	}
	return request
}

func uncausedWarnings(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	return logRecordsOf(logs.String(), uncausedRegistrationAnswer)
}

// An answer of status 400 or above that the registration route writes before any cause of the
// request is counted counts once under other, with a WARN that names the route and the status: a
// bare writeJSONError, and one written before a refusal through the writer, whose cause then counts
// nothing. Through the real v1API, so does a bare error of the route on the mux its gate opens, and
// a refusal its closed gate writes with no refusal writer to count its cause. A refusal through
// registrationRefusals.writeError, and a write after its cause's count in the same block, count
// their cause and not other; the zero refusal.Cause counts under other through the writer, once and
// with no WARN; a 2xx or 3xx answer, a body written with no status, an error
// answer of another route and one of a path an escaped slash splits differently count nothing.
// Controls: v1API without countUncaused fails both rows through it, and countUncaused moved inside
// apiAuth fails the gate's.
func TestAnErrorAnswerOfTheRegistrationRouteWithNoCauseCountsOther(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	requests := newListenerRequests(met)
	var logs bytes.Buffer
	logger := logging.NewWithWriter("test-machine", &logs)
	api := func(gate *startingGate) http.Handler {
		return v1API(listenerAPIAuth{logger: logger, requests: requests, route: gate.route, refusals: refusals}, gate)
	}
	bareRoute := newStartingGate("v1", logger)
	bareRoute.refusals = refusals
	bareRoutes := http.NewServeMux()
	bareRoutes.HandleFunc(subscribeRoute, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusTeapot, "bare")
	})
	bareRoute.open(bareRoutes)
	uncountedGate := newStartingGate("v1", logger)
	for _, row := range []struct {
		name        string
		path        string
		answer      http.HandlerFunc
		through     http.Handler
		counted     map[string]int64
		warnsStatus int
	}{
		{name: "a bare writeJSONError", path: subscribeRoute, answer: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, http.StatusTeapot, "bare")
		}, counted: map[string]int64{metrics.Other: 1}, warnsStatus: http.StatusTeapot},
		{name: "a bare writeJSONError before a refusal through the writer", path: subscribeRoute, answer: func(w http.ResponseWriter, r *http.Request) {
			writeJSONError(w, http.StatusTeapot, "bare")
			refusals.writeError(w, r, refusal.InvalidJSON, http.StatusBadRequest, "invalid json")
		}, counted: map[string]int64{metrics.Other: 1}, warnsStatus: http.StatusTeapot},
		{name: "a bare error of the route on the mux v1API's gate opens", path: subscribeRoute, through: api(bareRoute),
			counted: map[string]int64{metrics.Other: 1}, warnsStatus: http.StatusTeapot},
		{name: "a refusal v1API's closed gate writes with no refusal writer", path: subscribeRoute, through: api(uncountedGate),
			counted: map[string]int64{metrics.Other: 1}, warnsStatus: http.StatusServiceUnavailable},
		{name: "a refusal through writeError", path: subscribeRoute, answer: func(w http.ResponseWriter, r *http.Request) {
			refusals.writeError(w, r, refusal.Method, http.StatusMethodNotAllowed, "method not allowed")
		}, counted: map[string]int64{refusal.Method.String(): 1}},
		{name: "a write after its cause's count", path: subscribeRoute, answer: func(w http.ResponseWriter, r *http.Request) {
			refusals.count(r, refusal.Port)
			writeJSONError(w, http.StatusBadRequest, "port is not supported")
		}, counted: map[string]int64{refusal.Port.String(): 1}},
		{name: "the zero cause", path: subscribeRoute, answer: func(w http.ResponseWriter, r *http.Request) {
			refusals.writeError(w, r, refusal.Cause{}, http.StatusBadRequest, "the zero cause")
		}, counted: map[string]int64{metrics.Other: 1}},
		{name: "a 2xx answer", path: subscribeRoute, answer: func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"status": "registered"})
		}},
		{name: "a 3xx answer", path: subscribeRoute, answer: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/v1/elsewhere", http.StatusFound)
		}},
		{name: "a body with no status", path: subscribeRoute, answer: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "{}")
		}},
		{name: "an error answer of another route", path: "/v1/interests/unsubscribe", answer: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, http.StatusBadRequest, "session_id is required")
		}},
		{name: "an error answer of a path an escaped slash splits", path: "/v1/interests%2Fsubscribe", answer: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, http.StatusNotFound, "not found")
		}},
	} {
		before, warnedBefore := refusalCounts(t, chainMetrics(met)(t)), len(uncausedWarnings(t, &logs))
		serve := row.through
		if serve == nil {
			serve = refusals.countUncaused(logger, row.answer)
		}
		serve.ServeHTTP(httptest.NewRecorder(), loopbackRequest(http.MethodPost, row.path, "{}"))
		for cause, count := range refusalCounts(t, chainMetrics(met)(t)) {
			if grew := count - before[cause]; grew != row.counted[cause] {
				t.Errorf("%s: %s{cause=%q} grew by %d, want %d", row.name, registrationsRefusedMetric, cause, grew, row.counted[cause])
			}
		}
		warnings := uncausedWarnings(t, &logs)[warnedBefore:]
		switch {
		case row.warnsStatus == 0 && len(warnings) != 0:
			t.Errorf("%s: logged %v, want no WARN of an uncaused answer", row.name, warnings)
		case row.warnsStatus != 0 && (len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["route"] != subscribeRoute || warnings[0]["status"] != float64(row.warnsStatus)):
			t.Errorf("%s: logged %v, want one WARN naming route %s and status %d", row.name, warnings, subscribeRoute, row.warnsStatus)
		}
	}
}

// Every refusal of the registration route that this test drives through the route's own chain
// (v1API's wrapper of the route's writer, the request record, the startup gate, the API auth
// middleware and the v1 mux registerV1Routes builds) counts once under its own cause and none under
// other, with no WARN of an uncaused answer: not_ready before the gate opens; host_not_allowed,
// content_type_not_json, method, body_too_large, invalid_json, session_id_missing,
// session_id_reserved, port, not_requested and invalid_session_id on an open listener;
// unauthorized on a listener that takes a bearer; consumer_error on one with no session-consumer
// connection; and a registration answered 200 counts nothing. Control: a bare writeJSONError at
// the start of subscribeHandler (go test -overlay) fails each row that reaches the handler, naming
// other and the status.
func TestEveryRefusalOfTheRegistrationRouteCountsItsCauseAndNoneOther(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	requests := newListenerRequests(met)
	var logs bytes.Buffer
	logger := logging.NewWithWriter("test-machine", &logs)
	quiet := logging.NewWithWriter("test-machine", io.Discard)
	chain := func(token string, gate *startingGate) http.Handler {
		gate.refusals = refusals
		v1 := v1API(listenerAPIAuth{token: token, logger: logger, requests: requests, route: gate.route, refusals: refusals}, gate)
		outer := http.NewServeMux()
		outer.Handle("/v1", v1)
		outer.Handle("/v1/", v1)
		return outer
	}

	rig := newSessionConsumerRig(t)
	rig.deps.registrationRefusals = refusals
	gate := newStartingGate("v1", logger)
	open, guarded := chain("", gate), chain(listenerTestToken, gate)

	unconnectedGate := newStartingGate("v1", logger)
	unconnected := chain("", unconnectedGate)
	unconnectedRoutes := http.NewServeMux()
	registerV1Routes(unconnectedRoutes, holdRouteBounds(&listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: rig.harness.sessions, registrationRefusals: refusals}), "test-machine", quiet)
	unconnectedGate.open(unconnectedRoutes)

	drive := func(name string, handler http.Handler, request *http.Request, status int, cause refusal.Cause) {
		t.Helper()
		before := refusalCounts(t, chainMetrics(met)(t))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != status {
			t.Errorf("%s: answered %d (%s), want %d", name, recorder.Code, strings.TrimSpace(recorder.Body.String()), status)
		}
		for counted, count := range refusalCounts(t, chainMetrics(met)(t)) {
			want := int64(0)
			if counted == cause.String() {
				want = 1
			}
			switch grew := count - before[counted]; {
			case grew == want:
			case counted == metrics.Other:
				t.Errorf("%s: %s{cause=%q} grew by %d, want 0: the route answered %d with no refusal cause counted", name, registrationsRefusedMetric, counted, grew, recorder.Code)
			default:
				t.Errorf("%s: %s{cause=%q} grew by %d, want %d", name, registrationsRefusedMetric, counted, grew, want)
			}
		}
	}
	post := func(body string, edits ...func(*http.Request)) *http.Request {
		return loopbackRequest(http.MethodPost, subscribeRoute, body, edits...)
	}

	drive("a registration before the gate opens", open, post(consumerRegistration("ses_answers_early", "epoch-1")), http.StatusServiceUnavailable, refusal.NotReady)
	gate.open(rig.mux)
	drive("a registration for a host the open listener does not serve", open, post(consumerRegistration("ses_answers_host", "epoch-1"), func(r *http.Request) { r.Host = "refusals.example" }), http.StatusMisdirectedRequest, refusal.HostNotAllowed)
	drive("a text/plain registration", open, post(consumerRegistration("ses_answers_type", "epoch-1"), func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }), http.StatusUnsupportedMediaType, refusal.ContentTypeNotJSON)
	drive("GET of the registration route", open, loopbackRequest(http.MethodGet, subscribeRoute, ""), http.StatusMethodNotAllowed, refusal.Method)
	drive("a registration past the body limit", open, post("{}", func(r *http.Request) { r.ContentLength = apiBodyLimit + 1 }), http.StatusRequestEntityTooLarge, refusal.BodyTooLarge)
	drive("a registration that is no JSON", open, post("not json"), http.StatusBadRequest, refusal.InvalidJSON)
	drive("a registration naming no session", open, post("{}"), http.StatusBadRequest, refusal.SessionIDMissing)
	drive("a registration of a task subagent's address", open, post(`{"session_id":"`+contracts.TaskSubagentPrefix+`refused"}`), http.StatusBadRequest, refusal.SessionIDReserved)
	drive("a registration naming a port", open, post(`{"session_id":"ses_answers_port","port":1}`), http.StatusBadRequest, refusal.Port)
	drive("a registration asking for no consumer", open, post(`{"session_id":"ses_answers_unasked","self_subscribed":true,"topics":[]}`), http.StatusConflict, refusal.NotRequested)
	drive("a registration of a dotted session id", open, post(consumerRegistration("ses.answers.dotted", "epoch-1")), http.StatusConflict, refusal.InvalidSessionID)
	drive("a registration with a wrong bearer", guarded, post(consumerRegistration("ses_answers_bearer", "epoch-1"), bearer("not-the-token")), http.StatusUnauthorized, refusal.Unauthorized)
	drive("a registration on a listener with no session-consumer connection", unconnected, post(consumerRegistration("ses_answers_unconnected", "epoch-1")), http.StatusServiceUnavailable, refusal.ConsumerError)
	drive("a registration the listener takes", open, post(consumerRegistration("ses_answers_taken", "epoch-1")), http.StatusOK, refusal.Cause{})
	if warnings := uncausedWarnings(t, &logs); len(warnings) != 0 {
		t.Errorf("logged %v, want no WARN of an uncaused answer", warnings)
	}
}
