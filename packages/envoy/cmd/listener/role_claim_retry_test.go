package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func newRoleClaimRetryRig(t *testing.T, url string, clk clock.Clock, sessionIDs ...string) *roleClaimRetryRig {
	t.Helper()
	relay := startListenerRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	options := []store.OpenOption{store.WithReplicas(1)}
	if clk != nil {
		options = append(options, store.WithClock(clk.Now), store.WithTimerClock(clk))
	}
	registry, err := store.Open(t.Context(), client.Conn, options...)
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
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
	t.Cleanup(outside.StopWatch)
	waitForRegistry(t, outside)
	deps := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	if clk == nil {
		holdRouteBounds(deps)
	} else {
		deps.clock = clk
	}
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
	rig := newRoleClaimRetryRig(t, testnats.URL(t), nil, claimant)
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
	rig := newRoleClaimRetryRig(t, testnats.URL(t), nil, claimant)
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
			rig := newRoleClaimRetryRig(t, testnats.URL(t), nil, claimant)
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
					proxy := testnats.StartUnansweredSubjectInfoRelayOn(t, url, "KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+role)
					rig := newRoleClaimRetryRig(t, proxy.URL(), nil, claimant)
					if fault.err == bus.ErrNoLeaderAnswer {
						conn := testnats.Connect(t, url)
						t.Cleanup(conn.Close)
						if _, err := conn.Subscribe("leaderless.claim.guard", func(msg *natsgo.Msg) {
							_ = msg.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + "KV_" + bus.RoleClaimBucket + `","num_replicas":3},"state":{"messages":0},"cluster":{}}`))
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

func TestAConditionalRoleClaimKeepsItsGuardRefusalWhenAnotherGrantCommitsBeforeCleanup(t *testing.T) {
	t.Parallel()
	const claimant, other, role = "ses_conditional_refused", "ses_conditional_intervening", "legion-conditional-refused"
	for _, fault := range []struct {
		name       string
		detail     string
		refusal    string
		reads      int64
		unreadInfo bool
		leaderless bool
	}{
		{name: "write unknown", detail: bus.ErrWriteUnknown.Error(), refusal: `{"error":{"code":400,"err_code":10164,"description":"wrong last sequence"}}`, reads: 2},
		{name: "unreadable", detail: bus.ErrUnreadableSubject.Error(), refusal: `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`, reads: 2},
		{name: "leaderless", detail: bus.ErrNoLeaderAnswer.Error(), reads: 4, leaderless: true},
		{name: "initial guard API failure", detail: "guard unavailable", reads: 1, unreadInfo: true},
		{name: "10164 followed by reread API failure", detail: "guard unavailable", refusal: `{"error":{"code":400,"err_code":10164,"description":"wrong last sequence"}}`, reads: 2, unreadInfo: true},
		{name: "10071 above zero followed by reread API failure", detail: "guard unavailable", refusal: `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 7"}}`, reads: 2, unreadInfo: true},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			for _, holder := range []struct {
				name, session, condition string
				soft                     bool
			}{
				{"conditional same session and process", claimant, `,"if_claim_revision":0`, true},
				{"conditional different holder", other, `,"if_claim_revision":0`, true},
				{"plain soft same session and process", claimant, "", true},
				{"plain soft different holder", other, "", true},
				{"plain outright same session and process", claimant, "", false},
				{"plain outright different holder", other, "", false},
			} {
				t.Run(holder.name, func(t *testing.T) {
					t.Parallel()
					url := testnats.URL(t)
					infoSubject := "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket
					guardProxy := testnats.StartUnansweredSubjectInfoRelayOn(t, url, "KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+role)
					writeProxy := testnats.StartUnansweredRelayOn(t, guardProxy.URL(), "$KV."+bus.RoleClaimBucket+"."+role)
					rig := newRoleClaimRetryRig(t, writeProxy.URL(), nil, claimant, other)
					for _, sessionID := range []string{claimant, other} {
						if _, err := rig.outside.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, nil); err != nil {
							t.Fatalf("register %s's interests: %v", sessionID, err)
						}
					}
					conn := testnats.Connect(t, url)
					t.Cleanup(conn.Close)
					refused := make(chan *natsgo.Msg, 1)
					if _, err := conn.Subscribe("conditional.claim.refused", func(msg *natsgo.Msg) {
						refused <- msg
						_ = msg.Respond([]byte(fault.refusal))
					}); err != nil {
						t.Fatal(err)
					}
					var reads atomic.Int64
					committed := make(chan store.RoleClaim, 1)
					if _, err := conn.Subscribe("conditional.claim.guard", func(msg *natsgo.Msg) {
						snapshot, err := conn.RequestWithContext(t.Context(), infoSubject, msg.Data)
						if err != nil {
							t.Errorf("read the guard's stream snapshot: %v", err)
							_ = msg.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"stream snapshot failed"}}`))
							return
						}
						var page struct {
							State struct {
								Subjects map[string]uint64 `json:"subjects"`
							} `json:"state"`
						}
						if err := json.Unmarshal(snapshot.Data, &page); err != nil || page.State.Subjects["$KV."+bus.RoleClaimBucket+"."+role] != 0 {
							t.Errorf("the guard snapshot does not show an absent role: %s, %v", snapshot.Data, err)
						}
						last := reads.Add(1) == fault.reads
						if last {
							_, winner, err := rig.outside.SetRoleWithPrevious(t.Context(), store.RoleClaimRequest{
								SessionID: holder.session, MachineID: "test-machine", ClientInstanceID: "ci_conditional_refused", Role: role,
							})
							if err != nil {
								t.Errorf("commit the intervening claim: %v", err)
							}
							committed <- winner
						}
						if fault.leaderless {
							snapshot.Data = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + "KV_" + bus.RoleClaimBucket + `","num_replicas":3},"state":{"messages":0},"cluster":{}}`)
						} else if last && fault.unreadInfo {
							snapshot.Data = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"guard unavailable"}}`)
						}
						_ = msg.Respond(snapshot.Data)
					}); err != nil {
						t.Fatal(err)
					}
					if err := conn.Flush(); err != nil {
						t.Fatal(err)
					}
					guardProxy.Misdirect(0, int(fault.reads), "conditional.claim.guard")
					if fault.refusal != "" {
						writeProxy.Misdirect(0, 1, "conditional.claim.refused")
					}

					recorder := httptest.NewRecorder()
					request := httptest.NewRequest(http.MethodPost, "/v1/roles/set",
						strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":%t%s,"client_instance_id":"ci_conditional_refused"}`, claimant, role, holder.soft, holder.condition)))
					request.Header.Set("Content-Type", "application/json")
					rig.set.ServeHTTP(recorder, request)

					winner := testwait.Receive(t, "the intervening stored role grant", committed)
					if reads.Load() != fault.reads || guardProxy.Sent() != int(fault.reads) || winner.Revision == 0 || winner.GrantID == "" {
						t.Fatalf("guard reads %d, relayed requests %d, intervening claim %+v; want %d reads and a stored grant",
							reads.Load(), guardProxy.Sent(), winner, fault.reads)
					}
					wantWrites := 0
					if fault.refusal != "" {
						wantWrites = 1
						publish := testwait.Receive(t, "the explicitly refused role claim write", refused)
						attempt, err := store.DecodeRoleClaim(publish.Data)
						if err != nil {
							t.Fatalf("decode the refused claim: %v", err)
						}
						if publish.Header.Get(natsgo.ExpectedLastSubjSeqHdr) != "0" || attempt.GrantID == "" || attempt.GrantID == winner.GrantID {
							t.Fatalf("refused publish expected sequence %q and grant %q, intervening grant %q; want expected 0 and distinct attempts",
								publish.Header.Get(natsgo.ExpectedLastSubjSeqHdr), attempt.GrantID, winner.GrantID)
						}
					}
					if writeProxy.Sent() != wantWrites {
						t.Errorf("the conditional claim sent %d writes, want %d without another try", writeProxy.Sent(), wantWrites)
					}
					var answer listenerwire.APIError
					if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
						t.Fatalf("decode the claim's answer: %v", err)
					}
					if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
						answer.Code != listenerwire.CodeRoleClaimNotWritten || !strings.HasPrefix(answer.Error, busUnansweredPrefix) || !strings.Contains(answer.Error, fault.detail) {
						t.Errorf("conditional claim answered status %d, Retry-After %q, %+v; want 503, Retry-After 1, code %q and %s",
							recorder.Code, recorder.Header().Get("Retry-After"), answer, listenerwire.CodeRoleClaimNotWritten, fault.detail)
					}
					standing, err := rig.outside.RoleClaimFromLeader(t.Context(), role)
					if err != nil || standing.HolderSessionID != holder.session || standing.ClientInstanceID != "ci_conditional_refused" ||
						standing.GrantID != winner.GrantID || standing.Revision != winner.Revision {
						t.Fatalf("the stored claim after the route answered is %+v, %v; want the intervening grant %+v unchanged", standing, err, winner)
					}
					for _, sessionID := range []string{claimant, other} {
						row, _, err := rig.outside.RefreshAt(t.Context(), sessionID)
						if err != nil {
							t.Fatalf("read %s's interests after cleanup: %v", sessionID, err)
						}
						if hasRole := slices.Contains(row.Topics, contracts.RoleTopicPrefix+role); hasRole != (sessionID == holder.session) {
							t.Errorf("%s's role topic present %t after cleanup, want %t", sessionID, hasRole, sessionID == holder.session)
						}
					}
				})
			}
		})
	}
}

func TestARefusedRoleClaimsCleanupKeepsAnUnreadableSameSessionWinnersTopic(t *testing.T) {
	t.Parallel()
	const claimant, role = "ses_unreadable_cleanup", "legion-unreadable-cleanup"
	for _, fault := range []struct {
		name, answer string
	}{
		{"listed but unreadable", `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`},
		{"read error", `{"error":{"code":503,"err_code":10008,"description":"cleanup value read failed"}}`},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			messageSubject := "$JS.API.STREAM.MSG.GET.KV_" + bus.RoleClaimBucket
			readProxy := testnats.StartUnansweredRelayOn(t, url, messageSubject)
			writeProxy := testnats.StartUnansweredRelayOn(t, readProxy.URL(), "$KV."+bus.RoleClaimBucket+"."+role)
			rig := newRoleClaimRetryRig(t, writeProxy.URL(), nil, claimant)
			if _, err := rig.outside.Upsert(store.Interest{SessionID: claimant, MachineID: "test-machine"}, nil); err != nil {
				t.Fatalf("register the claimant's interests: %v", err)
			}
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			committed := make(chan store.RoleClaim, 1)
			refused := make(chan store.RoleClaim, 1)
			if _, err := conn.Subscribe("cleanup.claim.unreadable", func(msg *natsgo.Msg) {
				_ = msg.Respond([]byte(fault.answer))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Subscribe("cleanup.claim.refused", func(msg *natsgo.Msg) {
				attempt, err := store.DecodeRoleClaim(msg.Data)
				if err != nil {
					t.Errorf("decode the refused claim: %v", err)
				}
				refused <- attempt
				_, winner, err := rig.outside.SetRoleWithPrevious(t.Context(), store.RoleClaimRequest{
					SessionID: claimant, MachineID: "test-machine", Role: role, ClientInstanceID: "ci_cleanup_winner",
				})
				if err != nil {
					t.Errorf("commit the distinct same-session grant: %v", err)
				}
				committed <- winner
				readProxy.Misdirect(0, 100, "cleanup.claim.unreadable")
				_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`))
			}); err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			writeProxy.Misdirect(0, 1, "cleanup.claim.refused")
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/roles/set",
				strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"if_claim_revision":0,"client_instance_id":"ci_cleanup_refused"}`, claimant, role)))
			request.Header.Set("Content-Type", "application/json")
			rig.set.ServeHTTP(recorder, request)

			winner := testwait.Receive(t, "the distinct stored same-session grant", committed)
			attempt := testwait.Receive(t, "the refused claim", refused)
			readProxy.Misdirect(0, 0, "")
			if winner.Revision == 0 || winner.GrantID == "" || attempt.GrantID == "" || winner.GrantID == attempt.GrantID {
				t.Fatalf("the attempted grant %+v and stored winner %+v must be distinct", attempt, winner)
			}
			var answer listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the claim's answer: %v", err)
			}
			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
				answer.Code != listenerwire.CodeRoleClaimNotWritten || !strings.Contains(answer.Error, bus.ErrUnreadableSubject.Error()) {
				t.Errorf("the refused claim answered status %d, Retry-After %q, %+v; want its original unavailable refusal",
					recorder.Code, recorder.Header().Get("Retry-After"), answer)
			}
			standing, err := rig.outside.RoleClaimFromLeader(t.Context(), role)
			if err != nil || standing.HolderSessionID != claimant || standing.ClientInstanceID != "ci_cleanup_winner" ||
				standing.GrantID != winner.GrantID || standing.Revision != winner.Revision {
				t.Fatalf("the grant after clearing the fault is %+v, %v; want %+v unchanged", standing, err, winner)
			}
			row, _, err := rig.outside.RefreshAt(t.Context(), claimant)
			if err != nil || !slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
				t.Errorf("the same-session winner's role topic after clearing the fault is %+v, %v; want it preserved", row, err)
			}
		})
	}
}

type roleCleanupReadKV struct {
	natsgo.KeyValue
	leader  bus.KeyValue
	key     string
	observe *atomic.Bool
	began   chan context.Context
	ended   chan struct{}
}

func (kv roleCleanupReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key || !kv.observe.CompareAndSwap(true, false) {
		return kv.leader.NewestFromLeader(ctx, key)
	}
	kv.began <- ctx
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	close(kv.ended)
	return entry, err
}

func TestARefusedRoleClaimRestoresItsPossibleHoldersTopicBeforeItsFiniteHTTPCallerEnds(t *testing.T) {
	t.Parallel()
	const claimant, role = "ses_finite_cleanup", "legion-finite-cleanup"
	url := testnats.URL(t)
	messageSubject := "$JS.API.STREAM.MSG.GET.KV_" + bus.RoleClaimBucket
	readProxy := testnats.StartUnansweredRelayOn(t, url, messageSubject)
	writeProxy := testnats.StartUnansweredRelayOn(t, readProxy.URL(), "$KV."+bus.RoleClaimBucket+"."+role)
	rig := newRoleClaimRetryRig(t, writeProxy.URL(), clock.Real(), claimant)
	const unrelated = "notifications.cleanup.unrelated"
	if _, err := rig.outside.Upsert(store.Interest{SessionID: claimant, MachineID: "test-machine"}, []string{unrelated}); err != nil {
		t.Fatalf("register the claimant's interests: %v", err)
	}
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	observe := &atomic.Bool{}
	readBegan := make(chan context.Context, 1)
	readEnded := make(chan struct{})
	swapRegistryRoleHandle(t, rig.registry, func(base bus.KeyValue) bus.KeyValue {
		wrapped := roleCleanupReadKV{
			KeyValue: base.Legacy(), leader: base, key: role, observe: observe, began: readBegan, ended: readEnded,
		}
		return bus.NewKeyValue(wrapped, base.WatchHandle(), base.Streams())
	})
	unanswered := make(chan *natsgo.Msg, 1)
	if _, err := conn.Subscribe("finite.cleanup.unanswered", func(msg *natsgo.Msg) {
		unanswered <- msg
	}); err != nil {
		t.Fatal(err)
	}
	refused := make(chan *natsgo.Msg, 1)
	committed := make(chan store.RoleClaim, 1)
	if _, err := conn.Subscribe("finite.cleanup.refused", func(msg *natsgo.Msg) {
		refused <- msg
		rig.relay.pause("$KV."+bus.InterestBucket+"."+claimant, 1, func() {
			_, winner, err := rig.outside.SetRoleWithPrevious(t.Context(), store.RoleClaimRequest{
				SessionID: claimant, MachineID: "test-machine", Role: role, ClientInstanceID: "ci_finite_cleanup_winner",
			})
			if err != nil {
				t.Errorf("commit the distinct same-session grant during removal: %v", err)
			}
			readProxy.Misdirect(0, 1, "finite.cleanup.unanswered")
			observe.Store(true)
			committed <- winner
		})
		_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	writeProxy.Misdirect(0, 1, "finite.cleanup.refused")
	caller, cancel := context.WithTimeout(t.Context(), listenerSendRequestBudget-time.Second/2)
	defer cancel()
	callerEnd, _ := caller.Deadline()
	request := httptest.NewRequestWithContext(caller, http.MethodPost, "/v1/roles/set",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"if_claim_revision":0,"client_instance_id":"ci_finite_cleanup_refused"}`, claimant, role)))
	request.Header.Set("Content-Type", "application/json")
	answered := serveOnItsOwn(rig.set, request)
	publish := testwait.Receive(t, "the explicitly refused claim write", refused)
	attempt, err := store.DecodeRoleClaim(publish.Data)
	if err != nil {
		t.Fatalf("decode the refused claim: %v", err)
	}
	winner := testwait.Receive(t, "the distinct grant committed during topic removal", committed)
	read := testwait.Receive(t, "the actual post-removal ownership read", readBegan)
	testwait.Receive(t, "the post-removal ownership request to reach the unanswered NATS subject", unanswered)
	readEnd, bounded := read.Deadline()
	if !bounded || !readEnd.Before(callerEnd) {
		t.Errorf("the post-removal ownership read ends at %s, bounded %t; want it before the original HTTP caller end %s", readEnd, bounded, callerEnd)
	}
	removed, removedRevision, err := rig.outside.RefreshAtLeader(t.Context(), claimant)
	if err != nil || slices.Contains(removed.Topics, contracts.RoleTopicPrefix+role) {
		t.Fatalf("the unanswered ownership read did not follow topic removal: %+v at %d, %v", removed, removedRevision, err)
	}
	if caller.Err() != nil {
		t.Fatalf("the finite HTTP caller ended before its staged ownership read: %v", caller.Err())
	}
	testwait.Receive(t, "the actual unanswered ownership request to end", readEnded)
	recorder := testwait.Receive(t, "the refused claim's HTTP answer after compensation", answered)
	if caller.Err() != nil || !time.Now().Before(callerEnd) {
		t.Errorf("compensation and the HTTP answer consumed the original caller's whole budget ending at %s: %v", callerEnd, caller.Err())
	}
	if publish.Header.Get(natsgo.ExpectedLastSubjSeqHdr) != "0" || attempt.GrantID == "" ||
		winner.Revision == 0 || winner.GrantID == "" || winner.GrantID == attempt.GrantID {
		t.Errorf("the refused publish expected sequence %q with grant %+v, winner %+v; want expected 0 and distinct attempts",
			publish.Header.Get(natsgo.ExpectedLastSubjSeqHdr), attempt, winner)
	}
	if writeProxy.Sent() != 1 {
		t.Errorf("the conditional route sent %d writes, want exactly one refused attempt without another try", writeProxy.Sent())
	}
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer: %v", err)
	}
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		answer.Code != listenerwire.CodeRoleClaimNotWritten || !strings.Contains(answer.Error, bus.ErrUnreadableSubject.Error()) {
		t.Errorf("the finite claim answered status %d, Retry-After %q, %+v; want its original unavailable refusal",
			recorder.Code, recorder.Header().Get("Retry-After"), answer)
	}
	standing, err := rig.outside.RoleClaimFromLeader(t.Context(), role)
	if err != nil || standing.HolderSessionID != claimant || standing.ClientInstanceID != "ci_finite_cleanup_winner" ||
		standing.GrantID != winner.GrantID || standing.Revision != winner.Revision {
		t.Errorf("the stored claim after compensation is %+v, %v; want the intervening grant %+v unchanged", standing, err, winner)
	}
	row, revision, err := rig.outside.RefreshAtLeader(t.Context(), claimant)
	if err != nil || revision <= removedRevision || row.MachineID != "test-machine" ||
		!slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) || !slices.Contains(row.Topics, unrelated) {
		t.Errorf("the leader's interests after the HTTP answer are %+v at %d, %v; want compensation after removal revision %d preserving the registration and unrelated topic",
			row, revision, err, removedRevision)
	}
}

type heldRoleClaimGuardAnswer struct {
	bus.Requester
	subject  string
	reads    atomic.Int64
	entered  chan context.Context
	release  <-chan struct{}
	returned chan struct{}
}

func (r *heldRoleClaimGuardAnswer) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	answer, err := r.Requester.RequestWithContext(ctx, subject, data)
	if subject == r.subject && r.reads.Add(1) == 2 {
		r.entered <- ctx
		<-r.release
		close(r.returned)
	}
	return answer, err
}

func holdRoleClaimGuardReread(t *testing.T, registry *store.Registry, held *heldRoleClaimGuardAnswer) {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName("subjectGuard")
	current := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	api := current.Interface().(bus.JetStreamAPI)
	held.Requester = api.Requests
	api.Requests = held
	current.Set(reflect.ValueOf(api))
}

func TestARefusedRoleClaimKeepsItsHTTPNonwriteCodeWhileTheGuardRereadIsAbandoned(t *testing.T) {
	t.Parallel()
	for _, fault := range []struct {
		name, refusal string
		cleanup       error
	}{
		{"10164", `{"error":{"code":400,"err_code":10164,"description":"wrong last sequence"}}`, nil},
		{"10071 above zero", `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 7"}}`, nil},
		{"10071 at zero", `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`, nil},
		{"unanswered publish control", "", nil},
		{"unanswered with cleanup payload refusal", "", bus.ErrTooLarge},
		{"unanswered with cleanup publish denial", "", bus.ErrPublishDenied},
		{"unanswered with cleanup nonwrite", "", &bus.GuardedWriteNotAppliedError{Cause: bus.ErrUnreadableSubject}},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			for _, conditional := range []bool{false, true} {
				t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
					t.Parallel()
					const claimant, role = "ses_abandoned_refusal", "legion-abandoned-refusal"
					const unrelated = "notifications.team.abandoned-refusal"
					url := testnats.URL(t)
					writeProxy := testnats.StartUnansweredRelayOn(t, url, "$KV."+bus.RoleClaimBucket+"."+role)
					fake := clocktest.New(time.Now().UTC())
					rig := newRoleClaimRetryRig(t, writeProxy.URL(), fake, claimant)
					if _, err := rig.outside.Upsert(store.Interest{SessionID: claimant, MachineID: "test-machine", Dir: "/abandoned-refusal"}, []string{unrelated}); err != nil {
						t.Fatal(err)
					}
					conn := testnats.Connect(t, url)
					t.Cleanup(conn.Close)
					published := make(chan *natsgo.Msg, 1)
					if _, err := conn.Subscribe("abandoned.claim.refused", func(msg *natsgo.Msg) {
						published <- msg
						if fault.refusal != "" {
							_ = msg.Respond([]byte(fault.refusal))
						}
					}); err != nil {
						t.Fatal(err)
					}
					if err := conn.Flush(); err != nil {
						t.Fatal(err)
					}
					writeProxy.Misdirect(0, 1, "abandoned.claim.refused")
					released := make(chan struct{})
					var releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(released) }) }
					t.Cleanup(release)
					defer release()
					held := &heldRoleClaimGuardAnswer{
						subject: "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket,
						entered: make(chan context.Context, 1), release: released, returned: make(chan struct{}),
					}
					var faults *roleClaimFailureSequence
					if fault.refusal != "" {
						holdRoleClaimGuardReread(t, rig.registry, held)
					} else if fault.cleanup != nil {
						faults = failRoleClaimSequence(t, rig.registry, role, nil, fault.cleanup)
					}
					fake.Set(time.Now().UTC())
					outerEnd := fake.Now().Add(min(time.Minute, listenerSendRequestBudget))
					rawCaller, cancelCaller := fake.WithDeadline(context.Background(), outerEnd)
					defer cancelCaller()
					caller := drainDeadline{Context: rawCaller, at: outerEnd}
					condition := ""
					if conditional {
						condition = `,"if_claim_revision":0`
					}
					request := httptest.NewRequestWithContext(caller, http.MethodPost, "/v1/roles/set",
						strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"ci_abandoned_refusal"%s}`, claimant, role, condition)))
					request.Header.Set("Content-Type", "application/json")
					answered := serveOnItsOwn(rig.set, request)
					finished := false
					defer func() {
						release()
						cancelCaller()
						if !finished {
							fake.Set(outerEnd)
							testwait.ReceiveInCleanup(t, "the HTTP claim after releasing its held guard answer", answered)
						}
					}()
					publish := testwait.Receive(t, "the real claim publish before its refusal or lost answer", published)
					attempt, err := store.DecodeRoleClaim(publish.Data)
					if err != nil || attempt.GrantID == "" || publish.Header.Get(natsgo.ExpectedLastSubjSeqHdr) != "0" {
						t.Fatalf("the published request is not a generated expected-zero claim: %+v, %v, header %q", attempt, err, publish.Header.Get(natsgo.ExpectedLastSubjSeqHdr))
					}
					if fault.refusal != "" {
						testwait.Receive(t, "the real post-refusal guard answer held before returning to the claim", held.entered)
					}
					triesEnd := store.ClaimTriesDeadline(outerEnd, fake.Now())
					fake.AwaitArmedAt(t, "the HTTP claim's own tries deadline", triesEnd)
					fake.Set(triesEnd)
					recorder := testwait.Receive(t, "the actual HTTP answer before releasing the guard reread", answered)
					finished = true
					if caller.Err() != nil {
						t.Errorf("the HTTP caller ended before its cleanup answer: %v", caller.Err())
					}
					if fault.refusal != "" {
						select {
						case <-held.returned:
							t.Error("the guard reread returned before the HTTP answer; the abandonment schedule was not held")
						default:
						}
						release()
						testwait.Receive(t, "the held real guard answer after the HTTP answer", held.returned)
					}
					var answer listenerwire.APIError
					if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
						t.Fatalf("decode the actual HTTP answer: %v", err)
					}
					if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
						t.Errorf("the claim answered status %d, Retry-After %q, %+v; want 503 with Retry-After 1", recorder.Code, recorder.Header().Get("Retry-After"), answer)
					}
					if knownNonwrite := fault.refusal != ""; (answer.Code == listenerwire.CodeRoleClaimNotWritten) != knownNonwrite {
						t.Errorf("the actual HTTP answer is %+v after refusal %q; known nonwrite=%t", answer, fault.refusal, knownNonwrite)
					}
					if faults != nil {
						if faults.reads.Load() != 1 || faults.cleanupReads.Load() != 1 {
							t.Errorf("the unanswered write reached %d primary guard reads and %d cleanup leader reads; want one of each", faults.reads.Load(), faults.cleanupReads.Load())
						}
						if !strings.Contains(answer.Error, fault.cleanup.Error()) {
							t.Errorf("the HTTP diagnostic lost the joined cleanup failure %v: %+v", fault.cleanup, answer)
						}
					}
					if !strings.HasPrefix(answer.Error, busUnansweredPrefix) {
						t.Errorf("the HTTP failure lost its bus-unanswered classification: %+v", answer)
					}
					standing, err := rig.outside.RoleClaimFromLeader(t.Context(), role)
					if err != nil || standing.HolderSessionID != "" {
						t.Errorf("the refused or unanswered publish acquired the role: %+v, %v", standing, err)
					}
					row, _, err := rig.outside.RefreshAtLeader(t.Context(), claimant)
					if err != nil || row.MachineID != "test-machine" || row.Dir != "/abandoned-refusal" ||
						!slices.Contains(row.Topics, unrelated) || slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) != (fault.refusal == "") {
						t.Errorf("the HTTP failure did not distinguish speculative unknown-write retention from known-nonwrite cleanup: %+v, %v", row, err)
					}
				})
			}
		})
	}
}

type roleClaimFailureSequence struct {
	bus.Requester
	natsgo.KeyValue
	leader              bus.KeyValue
	subject, key        string
	first, cleanup      error
	reads, cleanupReads atomic.Int64
}

func (r *roleClaimFailureSequence) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if subject == r.subject && r.reads.Add(1) == 1 && r.first != nil {
		return nil, r.first
	}
	return r.Requester.RequestWithContext(ctx, subject, data)
}

func (r *roleClaimFailureSequence) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == r.key && r.reads.Load() > 0 && r.cleanup != nil {
		r.cleanupReads.Add(1)
		return nil, r.cleanup
	}
	return r.leader.NewestFromLeader(ctx, key)
}

func failRoleClaimSequence(t *testing.T, registry *store.Registry, role string, first, cleanup error) *roleClaimFailureSequence {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName("subjectGuard")
	guard := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	api := guard.Interface().(bus.JetStreamAPI)
	faults := &roleClaimFailureSequence{
		Requester: api.Requests, subject: "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket,
		key: role, first: first, cleanup: cleanup,
	}
	api.Requests = faults
	guard.Set(reflect.ValueOf(api))
	swapRegistryRoleHandle(t, registry, func(base bus.KeyValue) bus.KeyValue {
		faults.KeyValue, faults.leader = base.Legacy(), base
		return bus.NewKeyValue(faults, base.WatchHandle(), base.Streams())
	})
	return faults
}

func TestARoleClaimAnswersItsPrimaryFailureWithoutTakingItsCleanupStatus(t *testing.T) {
	t.Parallel()
	_, equivalentCAS := bustest.LegacyNamed(0, jetstream.ErrKeyExists)
	guardSubject := "$JS.API.STREAM.INFO.KV_" + bus.RoleClaimBucket
	uncertainRead := fmt.Errorf("%w: %w", fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, guardSubject, bus.ErrPublishUnconfirmed, guardSubject), natsgo.ErrTimeout)
	for _, tc := range []struct {
		name             string
		instanceBytes    int
		first, cleanup   error
		wantStatus       int
		wantCleanupReads int64
	}{
		{"payload refused", 2 << 20, nil, nil, http.StatusRequestEntityTooLarge, 0},
		{"payload refused and cleanup unavailable", 2 << 20, nil, errors.New("cleanup unavailable"), http.StatusRequestEntityTooLarge, 1},
		{"guard unavailable and cleanup refused", 32, errors.New("guard unavailable"), bus.ErrTooLarge, http.StatusServiceUnavailable, 1},
		{"publish denied and cleanup unavailable", 32, bus.ErrPublishDenied, errors.New("cleanup unavailable"), http.StatusForbidden, 1},
		{"a guard read whose refusal another send could have drawn and cleanup unavailable", 32, uncertainRead, errors.New("cleanup unavailable"), http.StatusServiceUnavailable, 1},
		{"guard unavailable and cleanup denied", 32, errors.New("guard unavailable"), bus.ErrPublishDenied, http.StatusServiceUnavailable, 1},
		{"ordinary refusal and cleanup denied", 32, errors.Join(errors.New("primary invalid request"), bus.ErrRefused), bus.ErrPublishDenied, http.StatusBadRequest, 1},
		{"publish denial precedes payload refusal", 32, errors.Join(bus.ErrTooLarge, bus.ErrPublishDenied), errors.New("cleanup unavailable"), http.StatusForbidden, 1},
		{"CAS conflict and cleanup refused", 32, bus.ErrSubjectExists, bus.ErrTooLarge, http.StatusServiceUnavailable, 2},
		{"equivalent modern and legacy CAS conflict", 32, equivalentCAS, bus.ErrTooLarge, http.StatusServiceUnavailable, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const claimant, role = "ses_primary_refusal", "legion-primary-refusal"
			rig := newRoleClaimRetryRig(t, testnats.URL(t), nil, claimant)
			faults := failRoleClaimSequence(t, rig.registry, role, tc.first, tc.cleanup)
			request := httptest.NewRequest(http.MethodPost, "/v1/roles/set",
				strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`,
					claimant, role, strings.Repeat("c", tc.instanceBytes))))
			answer := httptest.NewRecorder()
			rig.set.ServeHTTP(answer, request)
			if answer.Code != tc.wantStatus {
				t.Errorf("claim status %d, want primary failure status %d: %.400s", answer.Code, tc.wantStatus, answer.Body.String())
			}
			if faults.reads.Load() == 0 || faults.cleanupReads.Load() != tc.wantCleanupReads {
				t.Fatalf("the claim reached %d primary guard reads and %d cleanup leader reads; want a primary guard and %d cleanup failures", faults.reads.Load(), faults.cleanupReads.Load(), tc.wantCleanupReads)
			}
			var body listenerwire.APIError
			if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if tc.first != nil && !strings.Contains(body.Error, tc.first.Error()) {
				t.Errorf("the HTTP diagnostic lost the primary failure %v: %+v", tc.first, body)
			}
			if tc.cleanup != nil && !strings.Contains(body.Error, tc.cleanup.Error()) {
				t.Errorf("the HTTP diagnostic lost the joined cleanup failure %v: %+v", tc.cleanup, body)
			}
			if tc.wantStatus != http.StatusServiceUnavailable && body.Code != "" {
				t.Errorf("permanent refusal acquired a transient machine-readable code: %+v", body)
			}
			if tc.wantStatus == http.StatusRequestEntityTooLarge {
				if answer.Header().Get("Retry-After") != "" || !strings.Contains(answer.Body.String(), "max payload") {
					t.Errorf("permanent payload refusal became retryable or lost its bound: headers %v, body %.400s", answer.Header(), answer.Body.String())
				}
			} else if tc.wantStatus == http.StatusForbidden {
				if answer.Header().Get("Retry-After") != "" || !strings.Contains(answer.Body.String(), listenerwire.PublishDeniedPrefix) {
					t.Errorf("permanent publish denial became retryable: headers %v, body %.400s", answer.Header(), answer.Body.String())
				}
			} else if tc.wantStatus == http.StatusBadRequest {
				if answer.Header().Get("Retry-After") != "" {
					t.Errorf("permanent ordinary refusal became retryable: headers %v, body %+v", answer.Header(), body)
				}
			} else {
				if answer.Header().Get("Retry-After") != "1" || body.Code != listenerwire.CodeRoleClaimNotWritten {
					t.Errorf("cleanup refusal changed the primary unknown guard answer: headers %v, body %+v", answer.Header(), body)
				}
			}
			standing, err := rig.outside.RoleClaimFromLeader(t.Context(), role)
			if err != nil || standing.HolderSessionID != "" {
				t.Errorf("a refused claim stored a holder: %+v, %v", standing, err)
			}
		})
	}
}
