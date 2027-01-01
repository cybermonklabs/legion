//go:build natslive

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (r *edgeRig) sharedRoleClaims(t *testing.T) (bare, byToken http.Handler) {
	t.Helper()
	logger := r.harness.config.logger
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: r.harness.client, registry: r.deps.registry, sessions: r.deps.sessions, known: r.deps.known}))
	holdDeliveryBounds(deps.delivery)
	bare = roleSetHandler(deps, "shared-listener", logger)
	return bare, apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, r.broker), logger: logger}, bare)
}

func (r *edgeRig) recordKeyOf(t *testing.T, sessionID string) {
	t.Helper()
	recordKnown(t, r.deps.known, session.KnownSession{SessionID: sessionID, Principal: "person:outside@example.com", KeyThumbprint: r.caller.JKT()})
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
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	const priv, pub, source, peer, heir = "ses_renew_priv", "ses_renew_pub", "ses_renew_source", "ses_renew_peer", "ses_renew_heir"
	token := rig.personToken(priv, "PRIV")
	requireStatus(t, rig.subscribe(t, token, priv), http.StatusOK, "S_priv's registration")
	rig.placeElsewhere(t, pub, "PUB")
	rig.placeElsewhere(t, source, "PRIV")
	rig.placeElsewhere(t, peer, "PRIV")
	rig.placeElsewhere(t, heir, "PRIV")
	rig.recordKeyOf(t, heir)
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
