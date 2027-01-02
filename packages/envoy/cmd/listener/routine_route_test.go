package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	routineSendPath       = "/v1/messages/send/routine-v1"
	routinePublishPath    = "/v1/messages/publish/routine-v1"
	routineDeliveryHeader = "Envoy-Routine-Delivery"
)

func dispatchRouteCall(t *testing.T, routes http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(testwait.Context(t), method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
	recorder := httptest.NewRecorder()
	routes.ServeHTTP(recorder, request)
	return recorder
}

func dispatchSendBody(t *testing.T, target, key string, fields map[string]any) string {
	t.Helper()
	return messageJSON(t, map[string]any{
		"target_session": target, "source": "dispatch", "message": "A routine notice", "idempotency_key": key,
	}, fields)
}

func dispatchRolePublishBody(t *testing.T, role, class string, change func(*listenerwire.PublishRequest)) string {
	t.Helper()
	request := dispatchRolePublish(role)
	request.ControllerDelivery = class
	request.IdempotencyKey = request.IdempotencyKey + ":" + class
	if change != nil {
		change(&request)
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestTheRoutineRoutesTakeOnlyRoutineDispatchCopies(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	routes := v1Routes(t, d)
	const target = "ses_routine_route_target"
	role := legionclaim.RoleToken("infra", "INFRA-510", "planner")
	team := "notifications.team.routine-route"
	for _, row := range []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{name: "a classless Dispatch send", method: http.MethodPost, path: routineSendPath,
			body:   dispatchSendBody(t, target, "routine-route-classless", nil),
			status: http.StatusServiceUnavailable, code: listenerwire.CodeControllerDeliveryClassRequired},
		{name: "a deliberate Dispatch send", method: http.MethodPost, path: routineSendPath,
			body:   dispatchSendBody(t, target, "routine-route-deliberate", map[string]any{"controller_delivery": contracts.ControllerDeliveryDeliberate}),
			status: http.StatusBadRequest},
		{name: "a Search Dispatch send", method: http.MethodPost, path: routineSendPath,
			body:   dispatchSendBody(t, target, "routine-route-search", map[string]any{"controller_delivery": contracts.ControllerDeliverySearch, "search_intake": true}),
			status: http.StatusBadRequest},
		{name: "a routine send from another source", method: http.MethodPost, path: routineSendPath,
			body:   dispatchSendBody(t, target, "routine-route-agent", map[string]any{"source": "agent", "controller_delivery": contracts.ControllerDeliveryRoutine}),
			status: http.StatusBadRequest},
		{name: "an unguarded routine Dispatch send reaches the send route's guard", method: http.MethodPost, path: routineSendPath,
			body:   dispatchSendBody(t, target, "routine-route-unguarded", map[string]any{"controller_delivery": contracts.ControllerDeliveryRoutine}),
			status: http.StatusServiceUnavailable, code: listenerwire.CodeControllerDeliveryUnavailable},
		{name: "a GET of the routine send route", method: http.MethodGet, path: routineSendPath, status: http.StatusMethodNotAllowed},
		{name: "a classless Dispatch role publish", method: http.MethodPost, path: routinePublishPath,
			body:   dispatchRolePublishBody(t, role, "", nil),
			status: http.StatusServiceUnavailable, code: listenerwire.CodeControllerDeliveryClassRequired},
		{name: "a deliberate Dispatch role publish", method: http.MethodPost, path: routinePublishPath,
			body: dispatchRolePublishBody(t, role, contracts.ControllerDeliveryDeliberate, nil), status: http.StatusBadRequest},
		{name: "a Search Dispatch role publish", method: http.MethodPost, path: routinePublishPath,
			body: dispatchRolePublishBody(t, role, contracts.ControllerDeliverySearch, nil), status: http.StatusBadRequest},
		{name: "a routine Dispatch publish to a team topic", method: http.MethodPost, path: routinePublishPath,
			body: dispatchRolePublishBody(t, role, contracts.ControllerDeliveryRoutine, func(request *listenerwire.PublishRequest) {
				request.Topic = team
			}), status: http.StatusBadRequest},
		{name: "a GET of the routine publish form", method: http.MethodGet, path: routinePublishPath, status: http.StatusMethodNotAllowed},
	} {
		answer := dispatchRouteCall(t, routes, row.method, row.path, row.body)
		if answer.Code != row.status {
			t.Fatalf("%s on %s: status %d body %s, want %d", row.name, row.path, answer.Code, strings.TrimSpace(answer.Body.String()), row.status)
		}
		if got := answer.Header().Get(routineDeliveryHeader); got != "1" {
			t.Fatalf("%s on %s: %s header %q, want 1 on every answer of the routine routes", row.name, row.path, routineDeliveryHeader, got)
		}
		var refusal listenerwire.APIError
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Error == "" || refusal.Code != row.code {
			t.Fatalf("%s on %s: body %s (%v), want a refusal with code %q", row.name, row.path, strings.TrimSpace(answer.Body.String()), err, row.code)
		}
		if row.code == listenerwire.CodeControllerDeliveryClassRequired {
			if answer.Header().Get("Retry-After") != "1" || !slices.Equal(refusal.Expected, []string{controllerDeliveryField}) {
				t.Fatalf("%s on %s: Retry-After %q expected %v, want the classless answer: Retry-After 1 naming %s",
					row.name, row.path, answer.Header().Get("Retry-After"), refusal.Expected, controllerDeliveryField)
			}
		}
	}
	for _, pair := range []struct{ old, routine, body string }{
		{old: sendRoute, routine: routineSendPath, body: dispatchSendBody(t, target, "routine-route-classless-pair", nil)},
		{old: publishRoute, routine: routinePublishPath, body: dispatchRolePublishBody(t, role, "", nil)},
	} {
		was, got := classlessAnswer(t, routes, pair.old, pair.body), classlessAnswer(t, routes, pair.routine, pair.body)
		if got != was {
			t.Fatalf("the classless Dispatch answer on %s = %+v, want the answer %s gives: %+v", pair.routine, got, pair.old, was)
		}
	}
	if held := storedEnvelopes(t, client, contracts.LegacyAgentSubject(target)); len(held) != 0 {
		t.Fatalf("the stream holds %d copies for %s after the refused routine sends, want none", len(held), target)
	}
	assertNothingKept(t, client, role)

	kept := dispatchRouteCall(t, routes, http.MethodPost, routinePublishPath, dispatchRolePublishBody(t, role, contracts.ControllerDeliveryRoutine, nil))
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(kept.Body.Bytes(), &answer); kept.Code != http.StatusAccepted || err != nil || !answer.Kept {
		t.Fatalf("a routine Dispatch role publish on the routine form: status %d body %s (%v), want 202 kept", kept.Code, kept.Body.String(), err)
	}
	if got := kept.Header().Get(routineDeliveryHeader); got != "1" {
		t.Fatalf("the routine form's 202: %s header %q, want 1", routineDeliveryHeader, got)
	}
	if item := waitForKeptRoleMessage(t, client, role, answer.EventID); item.DispatchDeliveryClass() != contracts.ControllerDeliveryRoutine {
		t.Fatalf("the kept copy has class %q, want routine", item.DispatchDeliveryClass())
	}
}

type classlessRefusal struct {
	status                         int
	retryAfter, code, text, fields string
}

var refusedEventID = regexp.MustCompile(`event "[^"]*"`)

func classlessAnswer(t *testing.T, routes http.Handler, path, body string) classlessRefusal {
	t.Helper()
	answer := dispatchRouteCall(t, routes, http.MethodPost, path, body)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("the classless Dispatch answer on %s: body %s: %v", path, strings.TrimSpace(answer.Body.String()), err)
	}
	event := refusedEventID.FindString(refusal.Error)
	if event == "" || event == `event ""` {
		t.Fatalf("the classless Dispatch answer on %s names the event as %q in %q, want the refused copy's event id", path, event, refusal.Error)
	}
	if refusal.Code != listenerwire.CodeControllerDeliveryClassRequired {
		t.Errorf("the classless Dispatch answer on %s: %d %s, want the code %s", path, answer.Code, strings.TrimSpace(answer.Body.String()),
			listenerwire.CodeControllerDeliveryClassRequired)
	}
	return classlessRefusal{
		status: answer.Code, retryAfter: answer.Header().Get("Retry-After"), code: refusal.Code,
		text: refusedEventID.ReplaceAllString(refusal.Error, `event "<id>"`), fields: strings.Join(refusal.Expected, ","),
	}
}

func TestTheOldRoutesStillGuardRoutineCopies(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	routes := v1Routes(t, d)
	const target = "ses_old_route_routine_target"
	role := legionclaim.RoleToken("infra", "INFRA-511", "planner")

	sent := dispatchRouteCall(t, routes, http.MethodPost, sendRoute,
		dispatchSendBody(t, target, "old-route-routine", map[string]any{"controller_delivery": contracts.ControllerDeliveryRoutine}))
	var refusal listenerwire.APIError
	if err := json.Unmarshal(sent.Body.Bytes(), &refusal); sent.Code != http.StatusServiceUnavailable || err != nil ||
		refusal.Code != listenerwire.CodeControllerDeliveryUnavailable {
		t.Fatalf("an unguarded routine Dispatch send on %s: status %d body %s (%v), want 503 %s from the send route's guard",
			sendRoute, sent.Code, strings.TrimSpace(sent.Body.String()), err, listenerwire.CodeControllerDeliveryUnavailable)
	}
	if held := storedEnvelopes(t, client, contracts.LegacyAgentSubject(target)); len(held) != 0 {
		t.Fatalf("the stream holds %d copies for %s after the guard refused the unguarded routine send, want none", len(held), target)
	}

	published := dispatchRouteCall(t, routes, http.MethodPost, publishRoute, dispatchRolePublishBody(t, role, contracts.ControllerDeliveryRoutine, nil))
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(published.Body.Bytes(), &answer); published.Code != http.StatusAccepted || err != nil || !answer.Kept {
		t.Fatalf("a routine Dispatch role publish on %s: status %d body %s (%v), want 202 kept", publishRoute, published.Code, published.Body.String(), err)
	}
	item := waitForKeptRoleMessage(t, client, role, answer.EventID)
	if item.DispatchDeliveryClass() != contracts.ControllerDeliveryRoutine {
		t.Fatalf("the kept copy has class %q, want routine", item.DispatchDeliveryClass())
	}
	for name, answered := range map[string]*httptest.ResponseRecorder{sendRoute: sent, publishRoute: published} {
		if got := answered.Header().Get(routineDeliveryHeader); got != "" {
			t.Fatalf("%s answered with %s %q, want no routine header on the old routes", name, routineDeliveryHeader, got)
		}
	}
	const holder = "ses_old_route_routine_holder"
	subject := contracts.LegacyAgentSubject(holder)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if verdict := (&sessionRelays{}).controllerDeliveryFrame(testwait.Context(t), holder, "", bus.SessionMessage{Subject: subject, Data: data}); verdict != frameGivesBack() {
		t.Fatalf("the relay's intake of the routine copy the old publish route kept, without an epoch: %v, want it given back", verdict)
	}
}
