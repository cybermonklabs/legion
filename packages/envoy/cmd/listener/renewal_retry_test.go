package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type renewalCut struct {
	name    string
	planned bool
}

var renewalCuts = []renewalCut{
	{name: "the login's planned renewal", planned: true},
	{name: "a reconnect that no renewal planned"},
}

func (c renewalCut) cut(t *testing.T, client *bus.Client) {
	t.Helper()
	conn := client.Connection()
	if !c.planned {
		if err := conn.ForceReconnect(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !natscred.Renew(testwait.Context(t), conn) {
		t.Fatal("the planned renewal never read its connection connected again")
	}
}

func relayedListenerClient(t *testing.T) (*listenerRelay, *bus.Client, string) {
	t.Helper()
	url := testnats.URL(t)
	relay := startListenerRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return relay, client, url
}

func TestARegistrationWhoseKnownSessionReadAPlannedRenewalCutsIsAnsweredAndOneCutOtherwiseIsRefused(t *testing.T) {
	t.Parallel()
	for _, cut := range renewalCuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			relay, client, url := relayedListenerClient(t)
			rig := newKnownSessionRigOn(t, client, url)
			if rig.deps.client != client {
				t.Fatal("the rig's listener calls on another client than the one the relay carries, so the cut reaches none of its calls")
			}
			const sessionID = "ses_known_read_cut"

			relay.arm("$KV."+bus.KnownSessionBucket+"."+sessionID, 1)
			answers := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
				answers <- recorder
			}()
			testwait.Receive(t, "the registration's read of its known-session record to reach the silent relay", relay.swallowed)
			relay.arm("", 0)
			cut.cut(t, client)
			recorder := testwait.Receive(t, "the registration's answer", answers)

			if cut.planned && recorder.Code != http.StatusOK {
				t.Fatalf("the registration whose known-session read the planned renewal cut answered %d %s; want 200", recorder.Code, recorder.Body.String())
			}
			if !cut.planned && (recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "read the known-session record of "+sessionID)) {
				t.Fatalf("the registration whose known-session read a reconnect no renewal planned cut answered %d %s; want 503 naming that read", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestARegistrationWhoseClearAPlannedRenewalCutCountsTheFullPathOnce(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_clear_answer_cut"
	relay, client, url := relayedListenerClient(t)
	rig := newKnownSessionRigOn(t, client, url)
	met := metrics.New()
	counters := newProductionCheckCounters(met)
	rig.deps.checkCounters = counters
	rig.deps.consumers.checkCounters = counters
	registerAs(t, rig.known, "service:another-fleet", sessionID)

	reached, release := relay.holdClientWrite(client.Conn.Opts.Name, `"stream":"KV_`+bus.KnownSessionBucket+`"`)
	t.Cleanup(release)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
		answers <- recorder
	}()
	testwait.Receive(t, "the clear of the other principal's record to land and its answer to reach the held relay", reached)
	if !natscred.Renew(testwait.Context(t), client.Connection()) {
		t.Fatal("the planned renewal never read its connection connected again")
	}
	release()
	recorder := testwait.Receive(t, "the registration's answer", answers)

	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose clear's answer the planned renewal cut answered %d %s; want 200", recorder.Code, recorder.Body.String())
	}
	if full := termCounter(t, met, "envoy_listener_registrations_total", `{path="full"}`); full != 1 {
		t.Fatalf("the registration whose clear's answer the planned renewal cut moved envoy_listener_registrations_total full by %d; want 1: the retried admission runs the full path of the same request", full)
	}
}

func TestARegistrationMadeAgainAfterAPlannedRenewalIsJudgedByTheRecordItReadsAgain(t *testing.T) {
	t.Parallel()
	const sessionID, other = "ses_clear_cut_record_gone", "person:eve@example.com"
	relay, client, url := relayedListenerClient(t)
	rig := newKnownSessionRigOn(t, client, url)
	registerAs(t, rig.known, "service:another-fleet", sessionID)
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	known, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket on a connection of its own: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(direct), session.WithSessionReplicas(1), session.WithSessionClock(rig.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open the session registry on a connection of its own: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	othersToken := session.NewAdmissionToken(other, "")

	reached, release := relay.holdClientWrite(client.Conn.Opts.Name, `"stream":"KV_`+bus.KnownSessionBucket+`"`)
	t.Cleanup(release)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
		answers <- recorder
	}()
	testwait.Receive(t, "the clear of the other principal's record to land and its answer to reach the held relay", reached)
	if err := known.Delete(sessionID); err != nil {
		t.Fatalf("delete the session's known-session record: %v", err)
	}
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Title: sessionID, Projects: []string{}, BrokerToken: true, AdmissionToken: othersToken}
	if _, _, err := sessions.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
		t.Fatalf("store the entry of %s's registration without a key: %v", other, err)
	}
	if !natscred.Renew(testwait.Context(t), client.Connection()) {
		t.Fatal("the planned renewal never read its connection connected again")
	}
	release()
	recorder := testwait.Receive(t, "the registration's answer", answers)

	var refusal struct {
		Error string `json:"error"`
	}
	if recorder.Code != http.StatusForbidden || json.Unmarshal(recorder.Body.Bytes(), &refusal) != nil || refusal.Error != errRegistrationContinuity.Error() {
		t.Fatalf("the registration made again after the planned renewal, which reads no known-session record and %s's entry without a key, answered %d %s; want 403 for the registration's continuity, as a first registration that read them is answered", other, recorder.Code, recorder.Body.String())
	}
	stored, found, err := sessions.ReadEntry(testwait.Context(t), sessionID)
	if err != nil || !found || stored.AdmissionToken != othersToken {
		t.Fatalf("the session's entry is %+v (found %t, %v) after the refused registration, want %s's entry with its admission token %q", stored, found, err, other, othersToken)
	}
}

func relayedRoleRenewalRig(t *testing.T) (*listenerRelay, *bus.Client, *roleClaimRenewalRig) {
	t.Helper()
	relay := startListenerRelay(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, relay.relayed)
	clock := &listenerClock{now: time.Now()}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithClock(clock.Now), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the listener's registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)),
		session.WithSessionClock(clock.Now))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session registry's cache: %v", err)
	}
	rig := roleClaimRenewalRigOver(t, client, registry, sessions)
	rig.clock = clock
	return relay, client, rig
}

func (r *roleClaimRenewalRig) subscribeAsync(body string) <-chan *httptest.ResponseRecorder {
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		r.subscribe.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		answers <- recorder
	}()
	return answers
}

func TestARoleRenewalAPlannedRenewalCutsRenewsTheClaimAndOneCutOtherwiseLeavesItUnrenewed(t *testing.T) {
	t.Parallel()
	for _, cut := range renewalCuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			const (
				role      = "legion-controller"
				sessionID = "ses_role_renewal_cut"
			)
			relay, client, rig := relayedRoleRenewalRig(t)
			seeded := rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
			rig.clock.Advance(contracts.SessionHeartbeat)
			registered := rig.clock.Now().UnixMilli()

			relay.arm("$KV."+bus.RoleClaimBucket+"."+role, 1)
			answers := rig.subscribeAsync(fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.heartbeat"],"delivery":{"consumer":true,"epoch":"e"},"client_instance_id":%q}`, sessionID, holdingProcess))
			testwait.Receive(t, "the renewal's read of the role's claim to reach the silent relay", relay.swallowed)
			relay.arm("", 0)
			cut.cut(t, client)
			recorder := testwait.Receive(t, "the registration's answer", answers)
			if recorder.Code != http.StatusOK {
				t.Fatalf("the registration answered %d %s; want 200, as a role renewal's failure refuses none", recorder.Code, recorder.Body.String())
			}

			unrenewed := strings.Contains(rig.logs.String(), "listener subscribe left a role claim unrenewed")
			claim := rig.stored(role)
			if cut.planned && (unrenewed || claim.RenewedAt != registered) {
				t.Fatalf("after the planned renewal cut the claim's read, the claim was renewed at %d (want %d, claimed at %d) and the route logged:\n%s",
					claim.RenewedAt, registered, seeded.ClaimedAt, rig.logs.String())
			}
			if !cut.planned && (!unrenewed || claim.RenewedAt != seeded.RenewedAt) {
				t.Fatalf("after a reconnect no renewal planned cut the claim's read, the claim was renewed at %d (want it left at %d) and the route logged:\n%s",
					claim.RenewedAt, seeded.RenewedAt, rig.logs.String())
			}
		})
	}
}

func TestARoleAdoptionWhoseAnswerAPlannedRenewalCutIsNotRefusedAsSupersededByTheRetry(t *testing.T) {
	t.Parallel()
	const (
		role      = "legion-controller"
		sessionID = "ses_adoption_answer_cut"
	)
	relay, client, rig := relayedRoleRenewalRig(t)
	seeded := mustGrantEpochRole(t, rig.registry, sessionID, "", role)
	if seeded.HolderEpoch() == 0 || seeded.ClientInstanceID != "" {
		t.Fatalf("UNKNOWN: the grant left %+v, not a claim with an epoch that names no process, so no renewal adopts it", seeded)
	}
	testwait.Until(t, role+"'s claim to reach the role claim view", func() (string, bool) {
		held, err := rig.registry.RolesHeldBy(sessionID)
		return fmt.Sprintf("%s holds %v (%v)", sessionID, held, err), err == nil && slices.Contains(held, role)
	})
	rig.clock.Advance(contracts.SessionHeartbeat)
	registered := rig.clock.Now().UnixMilli()

	reached, release := relay.holdClientWrite(client.Conn.Opts.Name, `"stream":"KV_`+bus.RoleClaimBucket+`"`)
	t.Cleanup(release)
	answers := rig.subscribeAsync(fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.heartbeat"],"delivery":{"consumer":true,"epoch":"e"},"client_instance_id":%q,"holder_epochs":{%q:%d}}`,
		sessionID, holdingProcess, role, seeded.HolderEpoch()))
	testwait.Receive(t, "the adoption's write of the role's claim to land and its answer to reach the held relay", reached)
	if !natscred.Renew(testwait.Context(t), client.Connection()) {
		t.Fatal("the planned renewal never read its connection connected again")
	}
	release()
	recorder := testwait.Receive(t, "the registration's answer", answers)

	claim := rig.stored(role)
	if claim.HolderEpoch() <= seeded.HolderEpoch() || claim.ClientInstanceID != holdingProcess {
		t.Fatalf("UNKNOWN: the claim is %+v after the cut, want the adoption by %q, which raises the epoch past %d, to have landed", claim, holdingProcess, seeded.HolderEpoch())
	}
	if recorder.Code != http.StatusOK || strings.Contains(recorder.Body.String(), supersededReason) {
		t.Fatalf("the registration whose adoption's answer the planned renewal cut answered %d %s; want 200 refusing nothing: the retry's read finds the request's own adoption, and the route logged:\n%s",
			recorder.Code, recorder.Body.String(), rig.logs.String())
	}
	if claim.RenewedAt != registered || strings.Contains(rig.logs.String(), "listener subscribe left a role claim unrenewed") {
		t.Fatalf("the adopted claim was renewed at %d (want %d), and the route logged:\n%s", claim.RenewedAt, registered, rig.logs.String())
	}
}
