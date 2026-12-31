package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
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

func TestARoleRenewalAPlannedRenewalCutsRenewsTheClaimAndOneCutOtherwiseLeavesItUnrenewed(t *testing.T) {
	t.Parallel()
	for _, cut := range renewalCuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			const (
				role      = "legion-controller"
				sessionID = "ses_role_renewal_cut"
			)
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
			seeded := rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, clock.Now()))
			clock.Advance(contracts.SessionHeartbeat)
			registered := clock.Now().UnixMilli()

			relay.arm("$KV."+bus.RoleClaimBucket+"."+role, 1)
			answers := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				body := fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.heartbeat"],"delivery":{"consumer":true,"epoch":"e"},"client_instance_id":%q}`, sessionID, holdingProcess)
				recorder := httptest.NewRecorder()
				rig.subscribe.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
				answers <- recorder
			}()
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
