package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func stoppedAnswerRead(t *testing.T, mux *http.ServeMux, principal, route string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := testwait.Context(t)
	if principal != "" {
		ctx = withVerifiedPrincipal(ctx, principal)
	}
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, route+"?view="+listenerwire.StoppedAnswerRegistrationView, nil))
	return recorder
}

// The stopped answer view names, to Dispatch alone, the stopped Legion agent that a send to the
// session or to the role is handed to while its project answers, with the principal that registered
// it and the capabilities its registry entry lists: the send the test makes then reaches that agent,
// with its payload as sent, and once the project stops answering both routes answer 404. A route
// with no such agent is a 404, a worker whose session is still live or a role with a live holder a
// 409, a worker with no recorded principal a 409, and any caller but Dispatch a 403.
func TestTheStoppedAnswerViewNamesTheAgentASendIsHandedTo(t *testing.T) {
	t.Parallel()
	const (
		principal                = "person:ada@example.com"
		other                    = "person:eve@example.com"
		stopped, unsigned, plain = "ses_answer_stopped", "ses_answer_unsigned", "ses_answer_plain"
		live, holder             = "ses_answer_live", "ses_answer_holder"
	)
	rig := newKnownSessionRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	worker := legionAgentEntry(stopped, "INFRA-401", "implementer")
	worker.Capabilities = []string{answerKeyV1}
	liveWorker := legionAgentEntry(live, "INFRA-403", "implementer")
	heldWorker := legionAgentEntry(holder, "INFRA-404", "reviewer")
	agents := withLegionAgent(t, rig.deps, worker)
	for _, entry := range []legionagents.Entry{legionAgentEntry(unsigned, "INFRA-402", "implementer"), liveWorker, heldWorker} {
		putLegionAgent(t, agents, entry)
	}
	for _, sessionID := range []string{stopped, unsigned, plain, live, holder} {
		rig.register(t, sessionID, nil)
	}
	recordKnown(t, rig.known, session.KnownSession{SessionID: stopped, Principal: principal, Title: "a recorded session"})
	for _, sessionID := range []string{stopped, unsigned, plain} {
		rig.stop(t, sessionID)
	}
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+heldWorker.RoleToken+`"}`)
	testwait.Eventually(t, "the role lookup to name "+holder+" the live holder of "+heldWorker.RoleToken, func() bool {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(withVerifiedPrincipal(testwait.Context(t), testDispatchPrincipal), http.MethodGet, "/v1/roles/"+heldWorker.RoleToken, nil))
		return recorder.Code == http.StatusOK
	})
	unfoundRole := legionclaim.RoleToken("infra", "INFRA-499", "implementer")

	bySession, byRole := "/v1/registry/"+stopped, "/v1/roles/"+worker.RoleToken
	for _, route := range []string{bySession, byRole} {
		recorder := stoppedAnswerRead(t, rig.mux, testDispatchPrincipal, route)
		var got listenerwire.StoppedAnswerRegistration
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); recorder.Code != http.StatusOK || err != nil ||
			!reflect.DeepEqual(got, listenerwire.StoppedAnswerRegistration{SessionID: stopped, Principal: principal, Capabilities: worker.Capabilities}) {
			t.Fatalf("%s as Dispatch: status %d, body %s; want 200 naming %s, its principal %s and its capabilities %q", route, recorder.Code, recorder.Body.String(), stopped, principal, worker.Capabilities)
		}
		if cache := recorder.Header().Get("Cache-Control"); cache != "no-store" {
			t.Errorf("%s as Dispatch answers Cache-Control %q, want no-store", route, cache)
		}
	}

	for _, row := range []struct {
		name, principal, route string
		status                 int
		code                   string
	}{
		{"a session that is no Legion agent", testDispatchPrincipal, "/v1/registry/" + plain, http.StatusNotFound, ""},
		{"a role token no Legion agent holds", testDispatchPrincipal, "/v1/roles/" + unfoundRole, http.StatusNotFound, ""},
		{"a role that is no Legion role token", testDispatchPrincipal, "/v1/roles/reviewer", http.StatusNotFound, ""},
		{"a worker whose session is live", testDispatchPrincipal, "/v1/registry/" + live, http.StatusConflict, listenerwire.CodeStillRegistered},
		{"a role whose newest worker is live", testDispatchPrincipal, "/v1/roles/" + liveWorker.RoleToken, http.StatusConflict, listenerwire.CodeStillRegistered},
		{"a role that has a live holder", testDispatchPrincipal, "/v1/roles/" + heldWorker.RoleToken, http.StatusConflict, ""},
		{"a stopped worker with no recorded principal", testDispatchPrincipal, "/v1/registry/" + unsigned, http.StatusConflict, ""},
		{"a session read by another principal", other, bySession, http.StatusForbidden, ""},
		{"a role read by another principal", other, byRole, http.StatusForbidden, ""},
		{"a session read with no principal", "", bySession, http.StatusForbidden, ""},
		{"a role read with no principal", "", byRole, http.StatusForbidden, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := stoppedAnswerRead(t, rig.mux, row.principal, row.route)
			text := map[int]string{http.StatusNotFound: noStoppedAnswerWorker, http.StatusForbidden: stoppedAnswerReaders}[row.status]
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); recorder.Code != row.status || err != nil || refusal.Error == "" ||
				refusal.Code != row.code || (text != "" && refusal.Error != text) {
				t.Fatalf("%s: status %d, body %s; want %d with code %q", row.route, recorder.Code, recorder.Body.String(), row.status, row.code)
			}
		})
	}

	const payload = `{"event":{"id":7,"type":"comment.created"},"answer_origin":{"recipient":"person:ada","delivery":"delivery-1","route":"","origin":"origin-1"}}`
	handed := rig.send(t, stopped, map[string]any{"payload": payload})
	if handed.status != http.StatusOK || handed.Recipient != stopped {
		t.Fatalf("a send to %s: status %d, body %s; want 200 handed off to %s", stopped, handed.status, handed.raw, stopped)
	}
	count, data := handoffs(t, rig.harness.client, stopped)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want 1", count, stopped)
	}
	wire := decodeHandoff(t, data)
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(wire.Envelope, &envelope); err != nil || wire.TargetSession != stopped || envelope.Payload != payload {
		t.Fatalf("the stored hand-off is %s (%v), want one to %s whose envelope carries the payload %s as sent", data, err, stopped, payload)
	}

	stateAnswering(t, agents, "infra", false)
	for _, route := range []string{bySession, byRole} {
		if recorder := stoppedAnswerRead(t, rig.mux, testDispatchPrincipal, route); recorder.Code != http.StatusNotFound {
			t.Errorf("%s as Dispatch once the project does not answer: status %d, body %s; want 404", route, recorder.Code, recorder.Body.String())
		}
	}
}
