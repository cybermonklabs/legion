//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// TestAHostsListenerFreesARoleThoughItsGrantRefusesTheRecord runs the program under the grant that the sessions
// of its host share, which takes no takeover record and makes no bucket, so a shared listener made them before. A
// release still frees its role, and the reaper still frees the role of a session that is gone.
func TestAHostsListenerFreesARoleThoughItsGrantRefusesTheRecord(t *testing.T) {
	t.Parallel()
	const machine, released, reaped, gone = "freeing-host", "released-at-a-host", "reaped-at-a-host", "ses_gone_from_a_host"
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.FamilyDeny(natsgrant.Host(machine), natsgrant.FamilyGrantHost))})
	binary := listenertest.Binary(t, listenertest.Build{})
	shared := startListenerProcess(t, binary, server.AdminURL, "beside-the-freeing-host")
	shared.waitHealthy(t)
	shared.Terminate(t)
	shared.WaitExit(t, "its SIGTERM")
	admin := setupPublishTestClientOn(t, server.AdminURL)
	hub := newListenerDeliveryHarnessAt(t, admin, time.Now, nil)
	if _, err := hub.registry.Upsert(store.Interest{SessionID: freedHolder, MachineID: unrelayedMachine}, nil); err != nil {
		t.Fatalf("store the interest row of %s: %v", freedHolder, err)
	}
	hub.freedProcessClaims(t, freedHolder, released)
	holder := func(role string) string {
		t.Helper()
		claim, err := hub.registry.RoleClaim(testwait.Context(t), role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		return claim.HolderSessionID
	}

	listener := startListenerProcessAsIs(t, binary, server.URL(), machine,
		bus.NkeySeedEnvVar+"="+seed, bus.ListenerRoleEnvVar+"="+bus.ListenerRoleHost, "ENVOY_ROLE_CLAIM_REAP_INTERVAL=1s")
	listener.waitHealthy(t)
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/interests/unsubscribe",
		fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q}`, freedHolder, contracts.RoleTopicPrefix+released, freedProcess))
	if held := holder(released); status != http.StatusOK || held != "" {
		t.Errorf("the release is answered %d %s and leaves %s with %q, want 200 and no holder", status, body, released, held)
	}

	hub.freedProcessClaims(t, gone, reaped)
	if err := hub.sessions.Delete(testwait.Context(t), gone); err != nil {
		t.Fatalf("delete the record of %s: %v", gone, err)
	}
	ageRoleClaimBy(t, admin, reaped, 2*session.LiveWindow)
	testwait.Until(t, "the reaper to free "+reaped+", whose holder is gone", func() (string, bool) {
		held := holder(reaped)
		return fmt.Sprintf("%s is held by %q", reaped, held), held == ""
	})
	for _, role := range []string{released, reaped} {
		if records, err := admin.TakeoverRecords(testwait.Context(t), role); err != nil || len(records) != 0 {
			t.Errorf("the stream holds the takeover records %+v of %s (%v), want none", records, role, err)
		}
	}
}
