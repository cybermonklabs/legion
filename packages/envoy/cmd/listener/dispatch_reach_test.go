package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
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

func equipReachTestLegion(t *testing.T, d *listenerDeps) {
	t.Helper()
	registry, err := legionagents.Open(t.Context(), d.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	d.legionAgents = newLegionAgentRegistry(registry)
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
	requireDispatchReach(t, read(privOwner), privOwner, []string{"PRIV"}, []string{privRole})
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
	equipReachTestLegion(t, c.a.deps)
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

func TestRegistrationReclaimsUnarmedReachReservation(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "reach_unarmed", "notifications.team.reach-unarmed")
	s.caller = &ciphertoken.Caller{Session: s.id, Person: "person@example.com", Projects: []string{"PRIV"}, ProjectScope: ciphertoken.ProjectScopeNamed}
	c.register(t, s, "the authenticated full registration", wantFullPath)
	pending, err := c.a.deps.registry.BeginInterestScope(t.Context(), s.id, nil)
	if err != nil || pending == "" {
		t.Fatalf("reserve the interest scope: %q, %v", pending, err)
	}
	other := c.second(t, causeRigConfig{})
	equipReachTestLegion(t, other.deps)
	useDispatchPrincipal(other.deps, testDispatchPrincipal)
	issuer := newClusterIssuer(t)
	read := dispatchReachTestReader(t, apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: logging.New("test")}, other.mux), issuer)
	requireStatus(t, read(s.id), http.StatusServiceUnavailable, "the unarmed reservation before recovery")
	request := other.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body), s.caller)
	requireStatus(t, request, http.StatusOK, "another listener's authenticated registration")
	requireDispatchReach(t, read(s.id), s.id, []string{"PRIV"}, nil)
}

type reachSettlementFault struct {
	jetstream.KeyValue
	armed *atomic.Bool
	hits  *atomic.Int32
}

func (f reachSettlementFault) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	var row struct {
		Scope struct {
			Ready bool `json:"ready"`
		} `json:"dispatch_reach_scope"`
	}
	if f.armed.Load() && json.Unmarshal(value, &row) == nil && row.Scope.Ready && f.armed.CompareAndSwap(true, false) {
		f.hits.Add(1)
		return 0, errors.New("the test interrupted settlement after the role and credential writes")
	}
	return f.KeyValue.Update(ctx, key, value, last)
}

func TestRegistrationRecoversCompletedRoleReachWithExactGrant(t *testing.T) {
	t.Parallel()
	for _, matching := range []bool{true, false} {
		name := "exact grant"
		if !matching {
			name = "different grant for the same holder"
		}
		t.Run(name, func(t *testing.T) {
			var fault atomic.Bool
			var hits atomic.Int32
			c := newHeartbeatCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(kv.Legacy(), reachSettlementFault{KeyValue: kv.WatchHandle(), armed: &fault, hits: &hits}, kv.Streams())
			})}})
			s := newCauseSession(t, "reach_role_commit", "notifications.team.reach-role-commit")
			s.caller = &ciphertoken.Caller{Session: s.id, Person: "person@example.com", Projects: []string{"PRIV"}, ProjectScope: ciphertoken.ProjectScopeNamed}
			c.register(t, s, "the authenticated full registration", wantFullPath)
			const role, instance = "legion-priv-priv-7-architect", "reach-claim-process"
			fault.Store(true)
			claim := c.a.send(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, s.id, role, instance), s.caller)
			requireStatus(t, claim, http.StatusServiceUnavailable, "the interrupted settlement")
			if hits.Load() != 1 {
				t.Fatalf("the settlement fault fired %d times, want once", hits.Load())
			}
			landed, err := c.a.deps.registry.RoleClaimFromLeader(t.Context(), role)
			if err != nil || landed.HolderSessionID != s.id || landed.GrantID == "" {
				t.Fatalf("the interrupted operation did not write its role: %+v, %v", landed, err)
			}
			if !matching {
				_, newer, err := c.a.deps.registry.SetRoleWithPrevious(t.Context(), store.RoleClaimRequest{
					SessionID: s.id, MachineID: "test-machine", Role: role, ClientInstanceID: instance,
				})
				if err != nil || newer.GrantID == landed.GrantID {
					t.Fatalf("the replacement grant did not land: %+v, %v", newer, err)
				}
			}
			other := c.second(t, causeRigConfig{})
			equipReachTestLegion(t, other.deps)
			useDispatchPrincipal(other.deps, testDispatchPrincipal)
			issuer := newClusterIssuer(t)
			read := dispatchReachTestReader(t, apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: logging.New("test")}, other.mux), issuer)
			requireStatus(t, read(s.id), http.StatusServiceUnavailable, "the armed role operation before recovery")
			request := other.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body), s.caller)
			if !matching {
				requireStatus(t, request, http.StatusServiceUnavailable, "the prior operation's proof against a different grant")
				requireStatus(t, read(s.id), http.StatusServiceUnavailable, "the conflicting role grant after recovery")
				return
			}
			requireStatus(t, request, http.StatusOK, "recovery from the completed role operation")
			requireDispatchReach(t, read(s.id), s.id, []string{"PRIV"}, []string{role})
			after, err := other.deps.registry.RoleClaimFromLeader(t.Context(), role)
			if err != nil || after.GrantID != landed.GrantID || after.HolderEpoch() != landed.HolderEpoch() {
				t.Fatalf("recovery changed the role grant from %+v to %+v, %v", landed, after, err)
			}
		})
	}
}

func TestDispatchReachReadsCanonicalLegionAffiliationFromBothWriters(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	read := dispatchReachTestReader(t, rig.identity, rig.issuer)
	const first, second = "ses_reach_legion_single", "ses_reach_legion_batch"
	const issue, role, affiliation = "INFRA-448", "architect", "legion-infra-infra-448-architect"
	register := func(sessionID string) listenerwire.SessionReach {
		requireStatus(t, rig.subscribe(t, rig.personToken(sessionID), sessionID), http.StatusOK, "the authenticated registration")
		return requireDispatchReach(t, read(sessionID), sessionID, nil, nil)
	}
	beforeFirst, beforeSecond := register(first), register(second)
	started := time.Now().UTC().Format(time.RFC3339)
	entry := legionEntry(first, issue, role, started)
	path := "/v1/legion/agents/sessions/" + first
	requireStatus(t, rig.callShared(t, http.MethodPut, path, entry), http.StatusOK, "the single canonical affiliation writer")
	withFirst := requireDispatchReach(t, read(first), first, nil, []string{affiliation})
	batch := fmt.Sprintf(`{"entries":[%s,%s]}`, entry, legionEntry(second, issue, role, started))
	requireStatus(t, rig.callShared(t, http.MethodPut, "/v1/legion/agents", batch), http.StatusOK, "the batch canonical affiliation writer")
	withSecond := requireDispatchReach(t, read(second), second, nil, []string{affiliation})
	metadata := requireDispatchReach(t, read(first), first, nil, []string{affiliation})
	if beforeFirst.Revision == withFirst.Revision || beforeSecond.Revision == withSecond.Revision {
		t.Fatal("the first canonical affiliation did not change the scope revision")
	}
	if withFirst.Revision != metadata.Revision {
		t.Fatal("rewriting metadata for the same affiliation changed the scope revision")
	}
}

func TestLegacyRoleClaimLeavesOrdinaryUnprovedUnsubscribeAvailable(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	read := dispatchReachTestReader(t, rig.identity, rig.issuer)
	const legacy, broker = "ses_unproved_legacy_role", "ses_proved_broker_role"
	const topic = "notifications.dispatch.issue.PRIV.PRIV-7.>"
	body := func(sessionID string) string {
		return fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, sessionID, topic)
	}
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(legacy, "legacy", topic)), http.StatusOK, "legacy registration")
	claim := fmt.Sprintf(`{"session_id":%q,"role":"legacy-reviewer"}`, legacy)
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", claim), http.StatusOK, "legacy role claim on the unproved row")
	row, _, err := rig.deps.registry.FromLeader(t.Context(), legacy)
	generation, ready := row.ReachScope()
	if err != nil || generation != "" || ready {
		t.Fatalf("legacy claim left scope generation %q, ready %v, error %v", generation, ready, err)
	}
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/unsubscribe", body(legacy)), http.StatusOK, "legacy unsubscribe on the unproved row")
	row, _, err = rig.deps.registry.FromLeader(t.Context(), legacy)
	if err != nil || slices.Contains(row.Topics, topic) {
		t.Fatalf("the legacy topic remains in %v, read error %v", row.Topics, err)
	}

	owner := rig.namedToken(broker, "PRIV")
	requireStatus(t, rig.subscribe(t, owner, broker, topic), http.StatusOK, "authenticated private registration")
	requireStatus(t, rig.claimAs(t, owner, broker, privRole), http.StatusOK, "broker role claim on the proved row")
	requireDispatchReach(t, read(broker), broker, []string{"PRIV"}, []string{privRole})
	claim = fmt.Sprintf(`{"session_id":%q,"role":"legacy-reviewer"}`, broker)
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", claim), http.StatusForbidden, "legacy role claim on the proved row")
	requireDispatchReach(t, read(broker), broker, []string{"PRIV"}, []string{privRole})
}
