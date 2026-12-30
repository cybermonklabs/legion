package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestALapsedHoldersClaimStandsAndItsKeptRoleMessagesReachTheNextClaimant(t *testing.T) {
	t.Parallel()
	d, client, held := heldSessionKeptRoleDeps(t)
	uri := testnats.URL(t)
	const (
		role     = "kept-lapsed-next-claimant"
		holder   = "ses_kept_lapsed_away"
		claimant = "ses_kept_lapsed_next"
	)
	storeSessionHeartbeat(t, client, holder, held.Now().Add(-(session.LiveWindow + time.Minute)))
	if _, _, err := d.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}

	recorder, answer := publishToRole(t, d, role,
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_kept_lapsed_sender","message":"unread while the holder is away"}`)
	if recorder.Code != http.StatusAccepted || !answer.Kept || answer.KeptReason != string(roles.Lapsed) || answer.Holder != holder {
		t.Fatalf("publish to %s's lapsed holder: status %d, body %s; want 202, kept with reason %s, naming %s",
			role, recorder.Code, recorder.Body.String(), roles.Lapsed, holder)
	}
	waitForKeptRoleMessage(t, client, role, answer.EventID)

	lookup := httptest.NewRecorder()
	roleGetHandler(d, logging.New("test")).ServeHTTP(lookup, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	var refusal listenerwire.RoleRefusal
	if err := json.Unmarshal(lookup.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the lookup answer %s: %v", lookup.Body.String(), err)
	}
	if lookup.Code != http.StatusNotFound || string(refusal.Reason) != string(roles.Lapsed) || refusal.Holder != holder ||
		refusal.ClaimReleased == nil || *refusal.ClaimReleased {
		t.Fatalf("GET /v1/roles/%s: status %d, body %s; want 404 naming %s as %s with claim_released false",
			role, lookup.Code, lookup.Body.String(), holder, roles.Lapsed)
	}
	if standing, err := d.registry.RoleHolder(role); err != nil || standing != holder {
		t.Fatalf("%s's claim after the lookup = %q, %v; want %s's claim retained", role, standing, err, holder)
	}
	if item, ok := readKeptRoleMessage(t, client, role); !ok || item.EventID != answer.EventID {
		t.Fatalf("role %s's kept lane holds event %q (found %v) after the lookup; want event %s still kept", role, item.EventID, ok, answer.EventID)
	}

	frames := startStandIn(t, uri, claimant)
	if err := d.sessions.Put(claimant, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", claimant, err)
	}
	claim := httptest.NewRecorder()
	roleSetHandler(d, "test-machine", logging.New("test")).ServeHTTP(claim, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"`+claimant+`","role":"`+role+`"}`)))
	if claim.Code != http.StatusOK {
		t.Fatalf("%s's claim of %s: status %d, body %s; want 200", claimant, role, claim.Code, claim.Body.String())
	}
	if forwarded := expectFrames(t, frames, 1)[0]; forwarded.EventID != answer.EventID {
		t.Fatalf("%s received event %s, want the kept %s", claimant, forwarded.EventID, answer.EventID)
	}
	if standing, err := d.registry.RoleHolder(role); err != nil || standing != claimant {
		t.Fatalf("%s's holder after the claim = %q, %v; want %s", role, standing, err, claimant)
	}
}
