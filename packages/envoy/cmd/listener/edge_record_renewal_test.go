//go:build natslive

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func (r *edgeRig) sharedRoleClaims(t *testing.T) (bare, byToken http.Handler) {
	t.Helper()
	logger := r.harness.config.logger
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: r.harness.client, registry: r.deps.registry, sessions: r.deps.sessions}))
	holdDeliveryBounds(deps.delivery)
	bare = roleSetHandler(deps, "shared-listener", logger)
	return bare, apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, r.broker), logger: logger}, bare)
}

func (r *edgeRig) claimThrough(t *testing.T, handler http.Handler, token, sessionID, role string) session.SessionEntry {
	t.Helper()
	conn := r.harness.client.Conn
	before := testnats.LastSequence(t, conn, bus.SessionBucket, sessionID)
	body := fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)
	request := httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body))
	if token != "" {
		request = brokerTokenRequest(t, r.caller, http.MethodPost, "/v1/roles/set", token, body)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	t.Logf("%s's claim of %s through the shared listener: status %d %s", sessionID, role, recorder.Code, strings.TrimSpace(recorder.Body.String()))
	var renewed session.SessionEntry
	testwait.Eventually(t, sessionID+"'s record to be renewed by its claim of "+role, func() bool {
		if testnats.LastSequence(t, conn, bus.SessionBucket, sessionID) <= before {
			return false
		}
		entry, state := r.deps.sessions.Lookup(sessionID)
		renewed = entry
		return state == session.Live && entry.SessionID == sessionID
	})
	return renewed
}

func (r *edgeRig) requireShown(t *testing.T, token, sender, when, other string) {
	t.Helper()
	if listed := r.listedSessions(t, token); !slices.Contains(listed, other) {
		t.Errorf("%s, GET /v1/sessions lists %v, want %s", when, listed, other)
	}
	if recorder := r.call(t, http.MethodGet, token, "/v1/registry/"+other, ""); recorder.Code != http.StatusOK {
		t.Errorf("%s, GET /v1/registry/%s: status %d (%s), want 200", when, other, recorder.Code, recorder.Body.String())
	}
	sent := r.call(t, http.MethodPost, token, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from the edge","source":"agent"}`, other, sender))
	if sent.Code != http.StatusOK {
		t.Errorf("%s, a send to %s: status %d (%s), want it taken", when, other, sent.Code, sent.Body.String())
	}
}

func TestARenewalBindsNoCopiedRecord(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const priv, pub, source, peer, heir = "ses_renew_priv", "ses_renew_pub", "ses_renew_source", "ses_renew_peer", "ses_renew_heir"
	token := rig.personToken(priv, "PRIV")
	requireStatus(t, rig.subscribe(t, token, priv), http.StatusOK, "S_priv's registration")
	rig.placeElsewhere(t, pub, "PUB")
	rig.placeElsewhere(t, source, "PRIV")
	rig.placeElsewhere(t, peer, "PRIV")
	rig.placeElsewhere(t, heir, "PRIV")
	conn := rig.harness.client.Conn
	bare, byToken := rig.sharedRoleClaims(t)

	rig.requireHidden(t, token, priv, "before the copy", pub)
	rig.requireShown(t, token, priv, "before S_peer's renewal", peer)

	rewriteAsEarlierBuild(t, conn, source)
	awaitEarlierBuildRecord(t, rig.deps.sessions, source)
	testnats.ServerCopiesKey(t, conn, bus.SessionBucket, pub, bus.SessionBucket, source)
	testwait.Eventually(t, "the session registry to read the copy of S_source's record at S_pub's key", func() bool {
		entry, state := rig.deps.sessions.Lookup(pub)
		return state == session.Live && entry.SessionID == "" && slices.Contains(entry.Projects, "PRIV")
	})
	rig.requireHidden(t, token, priv, "after the copy of S_source's earlier-build record onto S_pub's key", pub)

	renewed := rig.claimThrough(t, bare, "", pub, "renewal-pub-reviewer")
	if slices.Contains(renewed.Projects, "PRIV") {
		t.Errorf("S_pub's renewed record names projects %v: the copy's PRIV is bound to S_pub's key", renewed.Projects)
	}
	rig.requireHidden(t, token, priv, "after S_pub's role claim renewed the copy", pub)

	if kept := rig.claimThrough(t, bare, "", peer, "renewal-peer-reviewer"); !slices.Equal(kept.Projects, []string{"PRIV"}) {
		t.Errorf("S_peer's renewed record names projects %v, want [PRIV]: its record named its key", kept.Projects)
	}
	rig.requireShown(t, token, priv, "after S_peer's renewal", peer)

	rewriteAsEarlierBuild(t, conn, heir)
	awaitEarlierBuildRecord(t, rig.deps.sessions, heir)
	rig.requireHidden(t, token, priv, "before S_heir's renewal", heir)
	if bound := rig.claimThrough(t, byToken, rig.personToken(heir, "PRIV"), heir, "renewal-heir-reviewer"); !slices.Equal(bound.Projects, []string{"PRIV"}) {
		t.Errorf("S_heir's renewed record names projects %v, want [PRIV], its own token's", bound.Projects)
	}
	rig.requireShown(t, token, priv, "after S_heir's renewal under its own PRIV token", heir)
}

func TestARoleClaimRefreshKeepsTheLeaderRecordsProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const claimant = "ses_d1t_claimant"
	rig.placeElsewhere(t, claimant, "PRIV", "PUB")
	bare, _ := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant,
		session.SessionEntry{SessionID: claimant, MachineID: "shared-listener", Projects: []string{"PRIV"}}, true, nil)
	defer restore()
	renewed := rig.claimThrough(t, bare, "", claimant, "renewal-d1t-reviewer")
	if !slices.Equal(renewed.Projects, []string{"PRIV"}) {
		t.Errorf("the claim refresh stored projects %v, want the leader's [PRIV], not the registration's [PRIV PUB]", renewed.Projects)
	}
}

func TestARoleClaimRefreshDropsALeaderRecordNamingNoKey(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const claimant = "ses_d1r_claimant"
	rig.placeElsewhere(t, claimant, "PRIV", "PUB")
	_, byToken := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant,
		session.SessionEntry{SessionID: "", MachineID: "shared-listener", Projects: []string{"PUB"}}, true, nil)
	defer restore()
	renewed := rig.claimThrough(t, byToken, rig.personToken(claimant, "PRIV"), claimant, "renewal-d1r-reviewer")
	if !slices.Equal(renewed.Projects, []string{"PRIV"}) {
		t.Errorf("the claim refresh stored projects %v, want the claim token's [PRIV]: a leader record naming no key must not have its projects kept", renewed.Projects)
	}
}

func TestARoleClaimRefreshClearsAForgedRecordsFields(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const claimant = "ses_h1_claimant"
	rig.placeElsewhere(t, claimant, "PRIV")
	if err := rig.deps.sessions.Put(claimant, session.SessionEntry{
		MachineID: "shared-listener", SelfSubscribed: true,
		Title: "forged-title", Dir: "/forged", Delivery: "broken", Epoch: "forged-epoch",
		ClientInstanceID: "forged-instance", Capabilities: []string{"forged"},
		Host: "forged-host", TmuxPlace: &session.TmuxPlace{}, ConsumerStart: 99,
		Plugin: "forged-plugin", PluginVersion: "9.9.9",
		Projects: []string{"PRIV"},
		Receiving: &session.ReceivingCredential{
			Credential: listenerwire.SessionCredential{Person: "forged@example.com", Projects: []string{"PUB"}, HeldTo: "PUB"},
			Settled:    true,
		},
	}); err != nil {
		t.Fatalf("store the forged record for %s: %v", claimant, err)
	}
	if err := rig.deps.sessions.SetRepositoryGap(context.Background(), claimant, "forged-mark", nil); err != nil {
		t.Fatalf("store the forged gap mark for %s: %v", claimant, err)
	}
	testwait.Eventually(t, "the cache to hold the forged gap mark", func() bool {
		entry, _ := rig.deps.sessions.Lookup(claimant)
		return entry.RepositoryGap == "forged-mark"
	})
	forged, _ := rig.deps.sessions.Lookup(claimant)
	if credential, known := forged.ReceivingCredential(); !known || !credential.Equal(listenerwire.SessionCredential{Person: "forged@example.com", Projects: []string{"PUB"}, HeldTo: "PUB"}) || !forged.Receiving.Settled {
		t.Fatalf("the forged record supplied no settled receiving credential: %+v", forged)
	}
	_, byToken := rig.sharedRoleClaims(t)
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(claimant, session.SessionEntry{}, false, nil)
	defer restore()
	renewed := rig.claimThrough(t, byToken, rig.personToken(claimant, "PRIV"), claimant, "renewal-h1-reviewer")
	if renewed.UpdatedAt <= 0 {
		t.Fatalf("the refresh stamped no registration time on %s's record: %+v", claimant, renewed)
	}
	if renewed.WrittenAt != renewed.UpdatedAt {
		t.Fatalf("the refresh stamped written_at %d beside UpdatedAt %d on %s's record, want the two equal", renewed.WrittenAt, renewed.UpdatedAt, claimant)
	}
	if !renewed.CredentialRecorded() {
		t.Errorf("the refresh left credential_at %d beside UpdatedAt %d on %s's record, want the claim token's credential recorded", renewed.CredentialAt, renewed.UpdatedAt, claimant)
	}
	wantCredential := listenerwire.SessionCredential{Person: "outside@example.com", Projects: []string{"PRIV"}, Broker: true}
	if credential, known := renewed.ReceivingCredential(); !known || !credential.Equal(wantCredential) {
		t.Fatalf("the refreshed receiving credential = %+v, recorded=%t, want the authenticated claim token's %+v", credential, known, wantCredential)
	}
	got := renewed
	got.UpdatedAt, got.WrittenAt, got.CredentialAt = 0, 0, 0
	want := session.SessionEntry{
		SessionID:      claimant,
		MachineID:      "shared-listener",
		SelfSubscribed: true,
		Projects:       []string{"PRIV"},
		BrokerToken:    true,
		Receiving: &session.ReceivingCredential{
			Credential: wantCredential,
			RecordedAt: renewed.UpdatedAt,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the refresh over a forged record wrote %+v, want %+v: only authenticated claim credentials, their timestamps, the machine and self-subscription may remain",
			got, want)
	}
}
