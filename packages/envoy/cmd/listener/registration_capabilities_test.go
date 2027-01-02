package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// answerKeyV1 is the capability Dispatch reads before it moves an answer (INFRA-204).
const answerKeyV1 = "answer_key/v1"

func liveMoveRead(t *testing.T, mux *http.ServeMux, sessionID string) (*httptest.ResponseRecorder, listenerwire.LiveMoveRegistration) {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx := withVerifiedPrincipal(testwait.Context(t), testDispatchPrincipal)
	mux.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/registry/"+sessionID+"?view="+listenerwire.LiveMoveRegistrationView, nil))
	var got listenerwire.LiveMoveRegistration
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode the live move registration of %s, %s: %v", sessionID, recorder.Body.String(), err)
		}
	}
	return recorder, got
}

// The live move view carries the capabilities of the session's current authenticated registration
// alone: the list its known-session record names beside RegistrationPrincipal, and only while the
// session's live entry declares the same list. Each step names the fault it catches.
func TestTheLiveMoveViewCarriesOnlyTheCurrentAuthenticatedRegistrationsCapabilities(t *testing.T) {
	t.Parallel()
	const (
		principal               = "person:ada@example.com"
		keyed, plain, successor = "ses_caps_keyed", "ses_caps_plain", "ses_caps_successor"
	)
	rig := newKnownSessionRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	// registerAs registers sessionID declaring declared (the field left out where it is nil), then
	// records its authenticated registration naming recorded, as a registration whose known-session
	// record landed writes it.
	registerAs := func(sessionID string, declared, recorded []string) {
		t.Helper()
		fields := map[string]any{}
		if declared != nil {
			fields["capabilities"] = declared
		}
		rig.register(t, sessionID, fields)
		recordKnown(t, rig.known, session.KnownSession{SessionID: sessionID, Principal: principal, Title: "a checked session", Capabilities: recorded})
	}
	requireCapabilities := func(sessionID string, want []string, after string) {
		t.Helper()
		recorder, got := liveMoveRead(t, rig.mux, sessionID)
		if recorder.Code != http.StatusOK || got.SessionID != sessionID || got.RegistrationPrincipal != principal || !slices.Equal(got.Capabilities, want) {
			t.Fatalf("after %s the live move view of %s answered %d %s; want 200 naming %s and the capabilities %q", after, sessionID, recorder.Code, recorder.Body.String(), principal, want)
		}
		if len(want) == 0 && strings.Contains(recorder.Body.String(), `"capabilities"`) {
			t.Fatalf("after %s the live move view of %s answered %s; want no capabilities field", after, sessionID, recorder.Body.String())
		}
	}
	requireRefused := func(sessionID, after string) {
		t.Helper()
		if recorder, _ := liveMoveRead(t, rig.mux, sessionID); recorder.Code != http.StatusNotFound || strings.Contains(recorder.Body.String(), answerKeyV1) {
			t.Fatalf("after %s the live move view of %s answered %d %s; want a 404 that names no capability", after, sessionID, recorder.Code, recorder.Body.String())
		}
	}

	// Present. Catches a view that never fills Capabilities, which makes every live move fail closed.
	registerAs(keyed, []string{answerKeyV1}, []string{answerKeyV1})
	requireCapabilities(keyed, []string{answerKeyV1}, "a registration that declares "+answerKeyV1)

	// Missing. Catches a view that adds a capability the session did not declare.
	registerAs(plain, nil, nil)
	requireCapabilities(plain, nil, "a registration that declares none")

	// Replaced by a newer registration of the same session. Catches a view that keeps or merges the
	// older registration's list.
	registerAs(keyed, []string{"send"}, []string{"send"})
	requireCapabilities(keyed, []string{"send"}, "a newer registration of the same session that declares send alone")

	// A newer registration whose known-session record has not landed: its entry declares none while
	// the record still names the older answer_key/v1. Catches a view read from the record alone.
	registerAs(keyed, nil, []string{answerKeyV1})
	requireCapabilities(keyed, nil, "a newer registration that declares none beside a record that still names "+answerKeyV1)

	// The inverse: the live entry declares answer_key/v1, the authenticated record names none.
	// Catches a view read from the live entry, which no authentication backs.
	registerAs(keyed, []string{answerKeyV1}, nil)
	requireCapabilities(keyed, nil, "an entry that declares "+answerKeyV1+" beside an authenticated record that names none")

	// Replaced by a replacement session. Catches a view of a session that is gone answering its last
	// list, and a successor's view answering its predecessor's.
	registerAs(keyed, []string{answerKeyV1}, []string{answerKeyV1})
	requireCapabilities(keyed, []string{answerKeyV1}, "the control: the predecessor declares "+answerKeyV1+" again")
	registerAs(successor, []string{"subscribe"}, []string{"subscribe"})
	rig.stop(t, keyed)
	requireRefused(keyed, "its replacement registered and it stopped")
	requireCapabilities(successor, []string{"subscribe"}, "it replaced "+keyed)

	// Stale: the authenticated record is past its retention while the session is still live.
	// Catches a view that answers an expired record's list; the step before is its control.
	rig.clock.Advance(session.KnownSessionRetention + time.Hour)
	requireRefused(successor, "its known-session record passed its retention")
}

// The stopped answer view carries the capabilities of the answering agent's current Legion agent
// entry alone, on the session's route and on the role's route. Each step names the fault it catches.
func TestTheStoppedAnswerViewCarriesOnlyTheCurrentAgentEntrysCapabilities(t *testing.T) {
	t.Parallel()
	const (
		principal               = "person:ada@example.com"
		keyed, plain, successor = "ses_stopped_caps_keyed", "ses_stopped_caps_plain", "ses_stopped_caps_next"
	)
	rig := newKnownSessionRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	keyedAgent := legionAgentEntry(keyed, "INFRA-411", "implementer")
	keyedAgent.Capabilities = []string{answerKeyV1}
	plainAgent := legionAgentEntry(plain, "INFRA-412", "implementer")
	agents := withLegionAgent(t, rig.deps, keyedAgent)
	putLegionAgent(t, agents, plainAgent)
	stopRecorded := func(sessionID string) {
		t.Helper()
		rig.register(t, sessionID, nil)
		recordKnown(t, rig.known, session.KnownSession{SessionID: sessionID, Principal: principal, Title: "a recorded session"})
		rig.stop(t, sessionID)
	}
	stopRecorded(keyed)
	stopRecorded(plain)
	routes := func(agent legionagents.Entry) []string {
		return []string{"/v1/registry/" + agent.SessionID, "/v1/roles/" + agent.RoleToken}
	}
	requireCapabilities := func(route, sessionID string, want []string, after string) {
		t.Helper()
		recorder := stoppedAnswerRead(t, rig.mux, testDispatchPrincipal, route)
		var got listenerwire.StoppedAnswerRegistration
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); recorder.Code != http.StatusOK || err != nil ||
			!reflect.DeepEqual(got, listenerwire.StoppedAnswerRegistration{SessionID: sessionID, Principal: principal, Capabilities: want}) {
			t.Fatalf("after %s %s answered %d %s; want 200 naming %s, %s and the capabilities %q", after, route, recorder.Code, recorder.Body.String(), sessionID, principal, want)
		}
	}

	// Present. Catches a view that never fills Capabilities from the entry.
	for _, route := range routes(keyedAgent) {
		requireCapabilities(route, keyed, []string{answerKeyV1}, "an entry that lists "+answerKeyV1)
	}

	// Missing. Catches a view that adds a capability the entry does not list.
	for _, route := range routes(plainAgent) {
		requireCapabilities(route, plain, nil, "an entry that lists none")
	}

	// Replaced by a newer entry of the same session. Catches a view that answers an older or merged list.
	keyedAgent.Capabilities = []string{"send"}
	putLegionAgent(t, agents, keyedAgent)
	for _, route := range routes(keyedAgent) {
		requireCapabilities(route, keyed, []string{"send"}, "a newer entry of the same session that lists send alone")
	}

	// The role's index copy still holds the older entry, as a write that ended after the session key
	// leaves it. Catches a role view that answers the copy's list rather than the session key's.
	older := keyedAgent
	older.Capabilities = []string{answerKeyV1}
	value, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	if _, err := kv.Put("role."+keyedAgent.RoleToken+"."+keyed, value); err != nil {
		t.Fatalf("write the older index copy: %v", err)
	}
	if copies, err := agents.ByRoleToken(testwait.Context(t), keyedAgent.RoleToken); err != nil || len(copies) == 0 || !slices.Equal(copies[0].Capabilities, []string{answerKeyV1}) {
		t.Fatalf("UNKNOWN: the role's index answers %+v, %v; want the older copy listing %s, so the step can fail", copies, err, answerKeyV1)
	}
	requireCapabilities("/v1/roles/"+keyedAgent.RoleToken, keyed, []string{"send"}, "the role's index copy fell behind its session key")

	// Replaced by a replacement session of the role. Catches a role view that names the replaced
	// agent or answers its list.
	next := legionAgentEntry(successor, "INFRA-411", "implementer")
	next.StartedAt, next.Capabilities = "2026-10-26T04:00:00Z", []string{"subscribe"}
	putLegionAgent(t, agents, next)
	stopRecorded(successor)
	requireCapabilities("/v1/roles/"+keyedAgent.RoleToken, successor, []string{"subscribe"}, "a replacement session took the role")

	// Stale: the authenticated registration is past its retention. Catches a view that still answers
	// a list; the steps before are its control.
	rig.clock.Advance(session.KnownSessionRetention + time.Hour)
	for _, route := range []string{"/v1/roles/" + keyedAgent.RoleToken, "/v1/registry/" + keyed} {
		if recorder := stoppedAnswerRead(t, rig.mux, testDispatchPrincipal, route); recorder.Code != http.StatusConflict || strings.Contains(recorder.Body.String(), "capabilities") {
			t.Fatalf("after the known-session records passed their retention %s answered %d %s; want a 409 that names no capability", route, recorder.Code, recorder.Body.String())
		}
	}
}
