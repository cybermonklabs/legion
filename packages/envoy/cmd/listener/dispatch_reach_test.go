package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func dispatchReachTestReader(t *testing.T, handler http.Handler, issuer clusterIssuer) func(string) *httptest.ResponseRecorder {
	t.Helper()
	token := issuer.token(t, testDispatchPrincipal)
	return func(sessionID string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, bearerRequest("/v1/registry/"+sessionID+"?view=dispatch_reach", "Bearer "+token))
		return recorder
	}
}

func requireDispatchReach(t *testing.T, recorder *httptest.ResponseRecorder, sessionID string, projects, roles []string) listenerwire.SessionReach {
	t.Helper()
	requireStatus(t, recorder, http.StatusOK, "Dispatch scope evidence")
	var answer listenerwire.SessionReach
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.SessionID != sessionID || answer.Revision == "" || answer.Projects == nil || answer.Roles == nil || answer.Topics == nil ||
		!slices.Equal(answer.Projects, projects) || !slices.Equal(answer.Roles, roles) || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("evidence for %s = %+v, want projects %v, roles %v and an uncacheable answer bound to the recipient", sessionID, answer, projects, roles)
	}
	return answer
}

func TestReachRequiresProvedSessionScope(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	read := dispatchReachTestReader(t, rig.identity, rig.issuer)
	const public, missing, loose = "ses_reach_public", "ses_reach_missing", "ses_reach_loose"
	owner := rig.namedToken(privOwner, "PRIV")
	requireStatus(t, rig.subscribe(t, owner, privOwner, privTopic), http.StatusOK, "private broker registration")
	live := requireDispatchReach(t, read(privOwner), privOwner, []string{"PRIV"}, nil)
	if live.InterestRevision == 0 || !slices.Contains(live.Topics, privTopic) {
		t.Fatalf("interest evidence = %+v, want the current interest row", live)
	}
	requireStatus(t, rig.subscribe(t, rig.personToken(public), public), http.StatusOK, "public broker registration")
	requireDispatchReach(t, read(public), public, nil, nil)

	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(loose, "loose")), http.StatusOK, "loose registration")
	requireStatus(t, read(loose), http.StatusServiceUnavailable, "empty projects written with a loose token")
	requireStatus(t, rig.callShared(t, http.MethodGet, "/v1/registry/"+privOwner+"?view=dispatch_reach&principal="+testDispatchPrincipal, ""), http.StatusForbidden, "shared token with a claimed Dispatch identity")
	requireStatus(t, rig.call(t, http.MethodGet, owner, "/v1/registry/"+privOwner+"?view=dispatch_reach", ""), http.StatusForbidden, "the recipient's own broker token")

	requireStatus(t, rig.claimAs(t, owner, privOwner, privRole), http.StatusOK, "authenticated role claim")
	claimed := requireDispatchReach(t, read(privOwner), privOwner, []string{"PRIV"}, []string{privRole})
	if claimed.Revision == live.Revision {
		t.Fatal("the scope revision survived a new role affiliation")
	}
	requireStatus(t, stopSession(t, rig.mux, privOwner, ""), http.StatusOK, "stop the registered private recipient")
	requireDispatchReach(t, read(privOwner), privOwner, []string{"PRIV"}, nil)
	notFound := read(missing)
	requireStatus(t, notFound, http.StatusNotFound, "absence in both registration sources")
	var refusal listenerwire.APIError
	if err := json.Unmarshal(notFound.Body.Bytes(), &refusal); err != nil || refusal.Code != "dispatch_reach_not_found" {
		t.Fatalf("the missing-session response = %s, %v", notFound.Body.String(), err)
	}
	unavailable := *rig.deps
	unavailable.known = &session.KnownSessions{}
	unavailableHandler := apiAuth(listenerAPIAuth{verifier: rig.issuer.verifier, logger: logging.New("test")}, sessionEntryHandler(&unavailable))
	readUnavailable := dispatchReachTestReader(t, unavailableHandler, rig.issuer)
	requireStatus(t, readUnavailable(missing), http.StatusServiceUnavailable, "a missing live row with no known-store answer")

	oldView := rig.call(t, http.MethodGet, owner, "/v1/registry/"+privOwner+"?include=stopped", "")
	requireStatus(t, oldView, http.StatusOK, "ordinary stopped session lookup")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(oldView.Body.Bytes(), &fields); err != nil || fields["projects"] != nil || fields["revision"] != nil {
		t.Fatalf("ordinary lookup published scope evidence: %s (%v)", oldView.Body.String(), err)
	}

	rewriteWithout(t, rig, bus.SessionBucket, public, "reach_registration")
	requireStatus(t, read(public), http.StatusServiceUnavailable, "legacy unbound live record")
	rewriteWithout(t, rig, bus.KnownSessionBucket, privOwner, "scope")
	requireStatus(t, read(privOwner), http.StatusServiceUnavailable, "legacy unproved stopped record")
}

func TestDispatchReachRejectsStaleStopWitnessAndForeignLiveRecord(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	read := dispatchReachTestReader(t, rig.identity, rig.issuer)
	const sessionID, other = "ses_reach_stop_witness", "ses_reach_foreign"
	token := rig.personToken(sessionID)
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "authenticated public registration")
	requireDispatchReach(t, read(sessionID), sessionID, nil, nil)
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := bucket.Get(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(other, entry.Value()); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, read(other), http.StatusServiceUnavailable, "writer entry stored under the wrong key")
	requireStatus(t, stopSession(t, rig.mux, sessionID, ""), http.StatusOK, "stop the authenticated registration")
	requireDispatchReach(t, read(sessionID), sessionID, nil, nil)
	rawPut(t, rig, bus.SessionBucket, sessionID, map[string]any{
		"session_id": sessionID, "machine_id": "test-machine", "updated_at": time.Now().UnixMilli(),
		"projects": []string{}, "admission_token": "unbound replacement",
	})
	if err := bucket.Delete(sessionID); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, read(sessionID), http.StatusServiceUnavailable, "a newer unbound registration's delete marker")
}

func TestDispatchReachRevisionSurvivesUnchangedHeartbeat(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "reach_heartbeat", "notifications.team.reach-heartbeat")
	s.caller = &ciphertoken.Caller{Session: s.id, Person: "person@example.com", Projects: []string{"PRIV"}, ProjectScope: ciphertoken.ProjectScopeNamed}
	useDispatchPrincipal(c.a.deps, testDispatchPrincipal)
	issuer := newClusterIssuer(t)
	read := dispatchReachTestReader(t, apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: logging.New("test")}, c.a.mux), issuer)
	c.register(t, s, "the authenticated full registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	before := requireDispatchReach(t, read(s.id), s.id, []string{"PRIV"}, nil)
	c.register(t, s, "the authenticated heartbeat", wantUnchangedPath)
	after := requireDispatchReach(t, read(s.id), s.id, []string{"PRIV"}, nil)
	if before.Revision != after.Revision {
		t.Fatalf("unchanged heartbeat moved scope revision from %s to %s", before.Revision, after.Revision)
	}
}
