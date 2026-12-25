package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

type roleClaimRetryRig struct {
	t        *testing.T
	relay    *listenerRelay
	registry *store.Registry
	sessions *session.SessionRegistry
	outside  *store.Registry
	set      http.Handler
	raced    atomic.Bool
}

func newRoleClaimRetryRig(t *testing.T, url string, sessionIDs ...string) *roleClaimRetryRig {
	t.Helper()
	relay := startListenerRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	waitForSessions(t, sessions)
	for _, sessionID := range sessionIDs {
		if err := sessions.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
	}
	outside, err := store.Open(t.Context(), setupPublishTestClient(t).Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry the interloping claim is made through: %v", err)
	}
	waitForRegistry(t, outside)
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions}))
	holdDeliveryBounds(deps.delivery)
	return &roleClaimRetryRig{
		t:        t,
		relay:    relay,
		registry: registry,
		sessions: sessions,
		outside:  outside,
		set:      roleSetHandler(deps, "test-machine", logging.New("test")),
	}
}

func (r *roleClaimRetryRig) landsDuringTheClaimsWrite(claimant, winner, role string) {
	r.t.Helper()
	r.relay.pause("$KV."+bus.InterestBucket+"."+claimant, 1, func() {
		if _, _, err := r.outside.SetRole(winner, "other-machine", role, false); err != nil {
			r.t.Errorf("the claim that lands under the one being made: %v", err)
		}
		r.raced.Store(true)
	})
}

func (r *roleClaimRetryRig) releasedDuringTheClaimsWrite(role, released string) {
	r.t.Helper()
	roles, err := setupPublishTestClient(r.t).JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		r.t.Fatalf("open the role bucket the release is made through: %v", err)
	}
	r.relay.pause("HPUB $KV."+bus.RoleClaimBucket+"."+role+" ", 1, func() {
		if _, err := roles.Put(role, []byte(`{"holder_session_id":"`+released+`"}`)); err != nil {
			r.t.Errorf("the claim that lands under the one being made: %v", err)
			return
		}
		if err := roles.Delete(role); err != nil {
			r.t.Errorf("the release of the claim that landed under the one being made: %v", err)
			return
		}
		r.raced.Store(true)
	})
}

func (r *roleClaimRetryRig) claim(body string) *httptest.ResponseRecorder {
	r.t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	r.set.ServeHTTP(recorder, request)
	if !r.raced.Load() {
		r.t.Fatalf("no claim landed under this one, so it never raced: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	return recorder
}

func (r *roleClaimRetryRig) standingClaim(role string) store.RoleClaim {
	r.t.Helper()
	claim, err := r.registry.RoleClaim(r.t.Context(), role)
	if err != nil {
		r.t.Fatalf("read role %s's claim: %v", role, err)
	}
	return claim
}

func TestARoleClaimWhoseRecordIsReplacedUnderItIsDecidedAgainOnTheRecordThatStands(t *testing.T) {
	t.Parallel()
	const (
		claimant = "ses_retry_claimant"
		lapsed   = "ses_retry_lapsed"
		role     = "legion-retry-decided-again"
	)
	rig := newRoleClaimRetryRig(t, testnats.URL(t), claimant)
	rig.landsDuringTheClaimsWrite(claimant, lapsed, role)

	recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"client_instance_id":%q}`, claimant, role, "ci_retry_claimant"))

	if recorder.Code != http.StatusOK {
		t.Fatalf("a soft claim whose record was replaced under it: status %d, body %s; want the 200 of a claim decided again on the record that stands",
			recorder.Code, recorder.Body.String())
	}
	claim := rig.standingClaim(role)
	if claim.HolderSessionID != claimant {
		t.Fatalf("%s is held by %q after the claim answered 200, want %q", role, claim.HolderSessionID, claimant)
	}
	if claim.ClientInstanceID != "ci_retry_claimant" {
		t.Fatalf("%s's claim names the process %q, want ci_retry_claimant: the claim that landed is the claimant's own",
			role, claim.ClientInstanceID)
	}
}

func TestARoleClaimStatingItsOwnRevisionIsRefusedWhenItsRecordMovesAndIsNeverDecidedAgain(t *testing.T) {
	t.Parallel()
	const (
		claimant = "ses_conditional_claimant"
		seeded   = "ses_conditional_seeded"
		winner   = "ses_conditional_winner"
		role     = "legion-retry-caller-precondition"
	)
	rig := newRoleClaimRetryRig(t, testnats.URL(t), claimant)
	if _, _, err := rig.outside.SetRole(seeded, "other-machine", role, false); err != nil {
		t.Fatalf("seed %s's claim on %s: %v", seeded, role, err)
	}
	required := rig.standingClaim(role).Revision
	if required == 0 {
		t.Fatalf("the seeded claim on %s reports revision 0, so there is no revision to require", role)
	}
	rig.landsDuringTheClaimsWrite(claimant, winner, role)

	recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"if_claim_revision":%d}`, claimant, role, required))

	if recorder.Code != http.StatusConflict {
		t.Fatalf("a conditional claim whose revision was taken under it: status %d, body %s; want 409",
			recorder.Code, recorder.Body.String())
	}
	var answer struct {
		Error         string `json:"error"`
		Role          string `json:"role"`
		Holder        string `json:"holder"`
		ClaimRevision uint64 `json:"claim_revision"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
	}
	standing := rig.standingClaim(role)
	if answer.Role != role || answer.Holder != winner || answer.ClaimRevision != standing.Revision {
		t.Fatalf("the refusal says role %q held by %q at revision %d; want %q held by %q at %d",
			answer.Role, answer.Holder, answer.ClaimRevision, role, winner, standing.Revision)
	}
	if standing.HolderSessionID != winner {
		t.Fatalf("%s is held by %q, want %q: a refused conditional claim is never decided again, and nothing is live under %q for it to supersede",
			role, standing.HolderSessionID, winner, winner)
	}
}

func TestARoleClaimWhoseWriteIsAnsweredUnknownIsAnsweredUnavailableAndHoldsNothing(t *testing.T) {
	t.Parallel()
	for name, soft := range map[string]bool{"an outright claim": false, "a soft claim": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const (
				claimant = "ses_unknown_claimant"
				released = "ses_unknown_released"
				role     = "legion-unknown-write"
			)
			rig := newRoleClaimRetryRig(t, testnats.URL(t), claimant)
			rig.releasedDuringTheClaimsWrite(role, released)

			recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":%t,"client_instance_id":"ci_unknown_claimant"}`, claimant, role, soft))

			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
				t.Fatalf("%s whose write the stream refused over a release made under it: status %d, Retry-After %q, body %s; want 503 with Retry-After 1, never a grant",
					name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
			}
			var answer listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
			}
			if answer.Code != listenerwire.CodeRoleClaimNotWritten || !strings.Contains(answer.Error, bus.ErrWriteUnknown.Error()) {
				t.Fatalf("the 503 is %+v, want code %q and the guard's unknown answer (%v)", answer, listenerwire.CodeRoleClaimNotWritten, bus.ErrWriteUnknown)
			}
			if claim := rig.standingClaim(role); claim.HolderSessionID != "" {
				t.Fatalf("%s is held by %q at revision %d after the claim's write was answered unknown, want no holder", role, claim.HolderSessionID, claim.Revision)
			}
		})
	}
}

func TestARoleClaimTheGuardDidNotWriteCanBeRetriedWithoutAHolderCondition(t *testing.T) {
	t.Parallel()
	const claimant, role = "ses_guard_refused_claimant", "legion-guard-refused-claim"
	for _, fault := range []struct {
		name string
		err  error
	}{
		{"unreadable", bus.ErrUnreadableSubject},
		{"leaderless", bus.ErrNoLeaderAnswer},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			for _, claim := range []struct {
				name, body string
			}{
				{"outright", ""},
				{"soft", `,"soft":true`},
				{"conditional", `,"if_claim_revision":0`},
			} {
				t.Run(claim.name, func(t *testing.T) {
					t.Parallel()
					url := testnats.URL(t)
					if fault.err == bus.ErrUnreadableSubject {
						url, _ = testnats.StartRefusingAtZero(t, "$KV."+bus.RoleClaimBucket+"."+role)
					}
					proxy := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.RoleClaimBucket)
					rig := newRoleClaimRetryRig(t, proxy.URL(), claimant)
					if fault.err == bus.ErrNoLeaderAnswer {
						conn := testnats.Connect(t, url)
						if _, err := conn.Subscribe("leaderless.claim.guard", func(msg *natsgo.Msg) {
							_ = msg.Respond([]byte(`{"config":{"num_replicas":3},"state":{"messages":0},"cluster":{}}`))
						}); err != nil {
							t.Fatal(err)
						}
						if err := conn.Flush(); err != nil {
							t.Fatal(err)
						}
						proxy.Misdirect(0, 4, "leaderless.claim.guard")
					}
					recorder := httptest.NewRecorder()
					request := httptest.NewRequest(http.MethodPost, "/v1/roles/set",
						strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"ci_guard_refused"%s}`, claimant, role, claim.body)))
					rig.set.ServeHTTP(recorder, request)
					var answer listenerwire.APIError
					if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
						t.Fatalf("decode the claim's answer: %v", err)
					}
					if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
						answer.Code != listenerwire.CodeRoleClaimNotWritten || !strings.Contains(answer.Error, fault.err.Error()) {
						t.Fatalf("claim answered status %d, Retry-After %q, %+v; want 503, Retry-After 1, code %q and %v",
							recorder.Code, recorder.Header().Get("Retry-After"), answer, listenerwire.CodeRoleClaimNotWritten, fault.err)
					}
					if held := rig.standingClaim(role); held.HolderSessionID != "" {
						t.Fatalf("the refused claim holds role %s as %+v, want no holder", role, held)
					}
				})
			}
		})
	}
}
