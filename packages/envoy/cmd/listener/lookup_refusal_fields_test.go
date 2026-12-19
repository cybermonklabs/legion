package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// refusalFieldReader is the session whose broker token reads the lookups of the rows below: a
// person's agent whose token lists INFRA, the project of the Legion project token infra.
const refusalFieldReader = "ses-refusal-reader"

// refusalFieldRig is one listener's /v1 behind apiAuth over the stores of one NATS account
// (handoffRig: a live window of a nanosecond and a gone horizon of an hour), read by
// refusalFieldReader's broker token. It is wired as main wires a listener: with the hand-off on
// every listener but an edge one (main.go builds a legionHandoff only where no edge grant is set),
// and, for edge, apiAuth admitting the broker token alone and holding every request to its
// projects, as an edge listener serving INFRA does. So the one difference an edge row makes is the
// edge itself.
type refusalFieldRig struct {
	*handoffRig
	handler http.Handler
	caller  *ciphertokentest.Caller
	token   string
}

func newRefusalFieldRig(t *testing.T, edge bool) *refusalFieldRig {
	t.Helper()
	rig := newHandoffRig(t, time.Nanosecond)
	var served []string
	if edge {
		served = []string{"INFRA"}
		rig.deps.handoff = nil
	}
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	token := "access-token-of-" + refusalFieldReader
	answer := sessionAnswer(refusalFieldReader, "outside@example.com", caller.JKT())
	answer.Projects = []string{"INFRA"}
	broker.Says(token, answer)
	auth := listenerAPIAuth{brokers: listenerBrokerTokens(t, broker), edgeProjects: served, logger: logging.NewWithWriter("refusal-fields", rig.logs)}
	return &refusalFieldRig{handoffRig: rig, handler: apiAuth(auth, rig.mux), caller: caller, token: token}
}

// get sends GET path through the whole stack, the credential and then the route, as the reader.
func (r *refusalFieldRig) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, http.MethodGet, path, r.token, ""))
	return recorder
}

// putUnreadable writes a record the listener cannot decode under key of the legion_agents bucket,
// as only a raw write of the bucket can.
func (r *refusalFieldRig) putUnreadable(t *testing.T, key string) {
	t.Helper()
	kv, err := r.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte(unreadableLegionRecord)); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

// requireRefusalField fails the test unless recorder is a 404 that carries key as true where
// want, and leaves the key out of the wire JSON otherwise, rather than writing it false. Where
// rest is not empty, the body must also be rest, the 404 as the listener wrote it before the
// field (without its newline), with only the key added where want: no other byte of the answer
// changed.
func requireRefusalField(t *testing.T, asked string, recorder *httptest.ResponseRecorder, key string, want bool, rest string) {
	t.Helper()
	body := recorder.Body.String()
	if recorder.Code != http.StatusNotFound {
		t.Errorf("%s: status %d (%s), want 404", asked, recorder.Code, strings.TrimSpace(body))
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &fields); err != nil {
		t.Errorf("%s: the 404 %s does not decode: %v", asked, strings.TrimSpace(body), err)
		return
	}
	raw, present := fields[key]
	switch {
	case want && string(raw) != "true":
		t.Errorf("%s: the 404 %s carries %s %q, want true", asked, strings.TrimSpace(body), key, raw)
	case !want && present:
		t.Errorf("%s: the 404 %s carries %s %s, want the key left out", asked, strings.TrimSpace(body), key, raw)
	}
	if rest == "" {
		return
	}
	wantBody := rest
	if want {
		wantBody = strings.TrimSuffix(rest, "}") + `,"` + key + `":true}`
	}
	if body != wantBody+"\n" {
		t.Errorf("%s: the 404 is %s, want %s", asked, strings.TrimSpace(body), wantBody)
	}
}

// A registry lookup's 404 (GET /v1/registry/<session_id>, in the form Dispatch reads before it
// sends, include=unresponsive,stopped, and in the plain form; the registration view, which reads
// the session bucket alone, never carries it) says
// handoff: true where a send to that session would now go to its Legion daemon, by the test the
// send applies (answeringAgent): the Legion agent registry names the session, its project last
// said that it answers, and the session has no record within the gone horizon. The row that says
// it is a stopped agent whose project answers, and each other row is that row with one thing
// changed, whose 404 leaves the key out with every other byte as it was: the project said it does
// not answer; the registry holds no entry for the session; the entry does not decode, which is
// answered as no entry with one WARN line per lookup, never with an error of the registry's; the
// session is past the live window but inside the gone horizon, which a send stores for, so only
// the plain lookup, which answers live sessions alone, is a 404; and an edge listener, which hands
// nothing off and answers a session with no record as one no listener has heard of.
func TestARegistryLookupSaysWhetherASendToTheStoppedSessionWouldBeHandedOff(t *testing.T) {
	t.Parallel()
	const unread = "listener could not read the legion agent registry for a session lookup's handoff; answering it false"
	gone := fmt.Sprintf(`{"error":"no live session %s; this listener does not know when it last registered","state":"gone"}`, handoffAgent)
	for _, tc := range []struct {
		name                                       string
		entry, unreadable, answering, unresponsive bool
		edge                                       bool
		want                                       bool
	}{
		{name: "a stopped Legion agent whose project answers", entry: true, answering: true, want: true},
		{name: "the agent, its project having said it does not answer", entry: true},
		{name: "a session the registry holds no entry for, the project answering", answering: true},
		{name: "the agent's entry not decoding, the project answering", unreadable: true, answering: true},
		{name: "the agent past the live window but inside the gone horizon, the project answering", entry: true, answering: true, unresponsive: true},
		{name: "the agent on an edge listener, the project answering", entry: true, answering: true, edge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusalFieldRig(t, tc.edge)
			switch {
			case tc.unreadable:
				rig.putUnreadable(t, "session."+handoffAgent)
			case tc.entry:
				rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
			}
			rig.beat(t, tc.answering, time.Now())
			rest := gone
			lookups := []string{"?include=unresponsive,stopped", "", "?view=registration"}
			if tc.unresponsive {
				if err := rig.sessions.Put(handoffAgent, session.SessionEntry{
					SelfSubscribed: true, MachineID: "handoff-test", Title: "Legion implementer · INFRA-204",
				}); err != nil {
					t.Fatalf("register %s: %v", handoffAgent, err)
				}
				entry, err := rig.sessions.Refresh(t.Context(), handoffAgent)
				if err != nil {
					t.Fatalf("read %s back: %v", handoffAgent, err)
				}
				if state := rig.sessions.EntryState(entry); state != session.Unresponsive {
					t.Fatalf("the session reads %s, want unresponsive: the row would prove nothing", state)
				}
				rest = fmt.Sprintf(`{"error":"no live session %s","state":"unresponsive","last_seen":%d}`, handoffAgent, entry.UpdatedAt)
				// include=unresponsive and the registration view answer such a session 200.
				lookups = []string{""}
			}
			for _, query := range lookups {
				asked := "GET /v1/registry/" + handoffAgent + query
				// view=registration reads the session bucket alone (writeSessionRegistration), so
				// its 404 never carries handoff: the control of the true row's other lookups.
				want := tc.want && query != "?view=registration"
				recorder := rig.get(t, "/v1/registry/"+handoffAgent+query)
				requireRefusalField(t, asked, recorder, "handoff", want, rest)
				var refusal listenerwire.NoLiveSessionRefusal
				if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
					t.Errorf("%s: decode %s: %v", asked, recorder.Body.String(), err)
					continue
				}
				if refusal.Handoff != want || !strings.HasPrefix(refusal.Error, "no live session "+handoffAgent) {
					t.Errorf("%s: decoded %+v, want handoff %t beside the no live session error", asked, refusal, want)
				}
			}
			wantWarned := 0
			if tc.unreadable {
				wantWarned = len(lookups) - 1 // view=registration makes no registry read
			}
			if warned := len(linesIn(rig.logs.String(), unread, map[string]any{"level": "WARN", "session_id": handoffAgent})); warned != wantWarned {
				t.Errorf("%d WARN lines say the lookup's handoff could not read the registry, want %d:\n%s", warned, wantWarned, rig.logs.String())
			}
		})
	}
}

// GET /v1/roles/<role>'s 404 of a role with no live holder says answering: true where the role is
// a Legion role token whose project last said that its daemon answers (legionProjectAnswers),
// whether or not the registry holds a session of the role: a role no claim holds, and one whose
// holder lapsed, its claim still standing. The rows that say it are a role whose newest session
// stopped, a role token the registry holds no session of, and a role whose stopped holder's claim
// stands, each under a project that answers. Each row that leaves the key out, with every other
// byte as it was, is the first with one thing changed: the project said it does not answer; the
// project's answering record does not decode, which is answered false with one WARN line, never
// with an error of the registry's; an edge listener, which hands nothing off; a role that is
// no Legion role's token; and a project controller's token, which the registry takes for the
// controller's entry but no hand-off takes.
func TestARoleLookupWithNoLiveHolderSaysWhetherTheRolesProjectAnswers(t *testing.T) {
	t.Parallel()
	const unread = "listener could not read the legion project's answering record for a role lookup's answering; answering it false"
	unclaimed := func(role string) string {
		return fmt.Sprintf(`{"error":"no holder for role %s","reason":"unclaimed","claim_revision":0}`, role)
	}
	for _, tc := range []struct {
		name                         string
		role                         string
		entry, unreadable, answering bool
		lapsed, edge                 bool
		want                         bool
	}{
		{name: "a Legion role no claim holds, its newest session stopped and its project answering", role: handoffRoleToken, entry: true, answering: true, want: true},
		{name: "the role, its project having said it does not answer", role: handoffRoleToken, entry: true},
		{name: "a role token the registry holds no session of, its project answering", role: handoffRoleToken, answering: true, want: true},
		{name: "the role whose stopped holder's claim stands, its project answering", role: handoffRoleToken, entry: true, answering: true, lapsed: true, want: true},
		{name: "the role, its project's answering record not decoding", role: handoffRoleToken, entry: true, unreadable: true},
		{name: "the role on an edge listener, its project answering", role: handoffRoleToken, entry: true, answering: true, edge: true},
		{name: "a role that is no Legion role's token, the project answering", role: "reviewer", entry: true, answering: true},
		{name: "a project controller's token, its project answering", role: "legion-infra-controller", entry: true, answering: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusalFieldRig(t, tc.edge)
			if tc.entry {
				rig.register(t, handoffArchitect, "INFRA-204", "architect", "2026-10-26T03:00:00Z")
			}
			if tc.unreadable {
				rig.putUnreadable(t, "project.infra")
			} else {
				rig.beat(t, tc.answering, time.Now())
			}
			rest := unclaimed(tc.role)
			if tc.lapsed {
				// The claim's holder has no session record: a stopped worker whose claim the role
				// reaper has not taken yet. The 404 names a claim revision this row does not
				// predict, so its other fields are read decoded below.
				if _, _, err := rig.deps.registry.SetRole(handoffArchitect, "handoff-test", tc.role, false); err != nil {
					t.Fatalf("claim %s for %s: %v", tc.role, handoffArchitect, err)
				}
				rest = ""
			}
			asked := "GET /v1/roles/" + tc.role
			recorder := rig.get(t, "/v1/roles/"+tc.role)
			requireRefusalField(t, asked, recorder, "answering", tc.want, rest)
			var refusal listenerwire.RoleRefusal
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("%s: decode %s: %v", asked, recorder.Body.String(), err)
			}
			wantReason, wantHolder := roles.Unclaimed, ""
			if tc.lapsed {
				wantReason, wantHolder = roles.Lapsed, handoffArchitect
			}
			if refusal.Answering != tc.want || refusal.Reason != wantReason || refusal.Holder != wantHolder {
				t.Errorf("%s: decoded %+v, want answering %t, reason %s and holder %q", asked, refusal, tc.want, wantReason, wantHolder)
			}
			wantWarned := 0
			if tc.unreadable {
				wantWarned = 1
			}
			if warned := len(linesIn(rig.logs.String(), unread, map[string]any{"level": "WARN", "role_token": tc.role})); warned != wantWarned {
				t.Errorf("%d WARN lines say the lookup's answering could not read the project's record, want %d:\n%s", warned, wantWarned, rig.logs.String())
			}
		})
	}
}
