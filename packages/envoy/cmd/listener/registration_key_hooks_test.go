//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestBrokerHeartbeatKeepsItsProofWithoutKnownSessionWrites(t *testing.T) {
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "stable_proof", "notifications.team.stable-proof")
	s.caller = &ciphertoken.Caller{
		Session: s.id, Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson,
		KeyThumbprint: "stable-heartbeat-key",
	}
	first := c.register(t, s, "first registration", wantFullPath)
	var proof string
	if err := json.Unmarshal(registrationKeyFields(t, []byte(first.raw))["registration_proof"], &proof); err != nil || proof == "" {
		t.Fatalf("first registration did not issue a proof: %v", err)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	s.body = s.body.with("registration_proof", proof)
	for range 3 {
		answer, _ := requireHeartbeatRequests(t, c, s, "unchanged heartbeat with its current proof", unchangedHeartbeatRequests(s.id, nil, nil))
		fields := registrationKeyFields(t, []byte(answer.raw))
		if fields["registration_proof"] != nil || fields["registration_proof_revision"] != nil || fields["registration_proof_bucket"] != nil {
			t.Error("the unchanged heartbeat returned proof fields")
		}
	}
}

func TestOrdinaryDispatchRegistryLookupReadsNoMoveEvidence(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	registerWithKey(t, rig, rig.caller, "registry-read-count-token")
	dispatch, token := listenerForDispatch(t, rig.deps, rig.routes)
	conn := rig.deps.client.Connection()
	wire := watchCauseWire(t, conn.ConnectedUrl(), "$JS.API.STREAM.MSG.GET.>")
	wire.follows = []causeWireConn{{"listener registry connection", conn.PublishMsg}}
	read := func(query string) map[string]int {
		t.Helper()
		from := wire.sync(t)
		req := httptest.NewRequest(http.MethodGet, "/v1/registry/"+registrationKeySession+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		answer := httptest.NewRecorder()
		dispatch.ServeHTTP(answer, req)
		wire.sync(t)
		requireStatus(t, answer, http.StatusOK, query)
		if strings.HasPrefix(query, "?include=") {
			fields := registrationKeyFields(t, answer.Body.Bytes())
			for _, field := range []string{"key_thumbprint", "proof_hash", "registration_principal"} {
				if _, present := fields[field]; present {
					t.Errorf("an ordinary registry lookup returned %s", field)
				}
			}
		}
		requests, _ := heartbeatRequests(t, wire, from, "")
		return requests
	}
	entryRead := "leader read " + testnats.KVSubject(bus.SessionBucket, registrationKeySession)
	evidenceRead := "leader read " + testnats.KVSubject(bus.KnownSessionBucket, registrationKeySession)
	for _, query := range []string{"?include=unresponsive", "?include=unresponsive,stopped"} {
		if got := read(query); got[entryRead] != 0 || got[evidenceRead] != 0 {
			t.Fatalf("ordinary Dispatch registry lookup %s made %d session and %d known-session leader reads; want neither", query, got[entryRead], got[evidenceRead])
		}
	}
	if got := read("?view=live-move-registration"); got[entryRead] != 1 || got[evidenceRead] != 1 {
		t.Fatalf("move lookup made %d session and %d known-session leader reads; want one each", got[entryRead], got[evidenceRead])
	}
}

func TestAKeyedRecordWithNoRecordedPrincipalIsKeptFromAnotherPerson(t *testing.T) {
	t.Run("cleared for the same person, whose registration then failed", func(t *testing.T) {
		rig := newRegistrationKeyRig(t)
		restored, eve := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
		signIn := boxClaims("ada@example.com", "lost-box", rig.caller)
		signIn.Machine = ""
		signIn.ProjectScope, signIn.Scope, signIn.SignIn = ciphertoken.ProjectScopeConsented, "person", "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d14"
		lost := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "lost-box", signIn, ""}, http.StatusOK)
		var failing atomic.Bool
		failing.Store(true)
		rig.deps.known.SetRegistrationWriteFault(func(context.Context, string, []byte) error {
			if failing.Load() {
				return errors.New("the registration's record write is refused")
			}
			return nil
		})
		t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
		restore := continuityRegistration{rig.handler, restored, "restored-host", boxClaims("ada@example.com", "restored-host", restored), ""}
		registerForContinuity(t, rig, restore, http.StatusServiceUnavailable)
		record, found, err := rig.deps.known.Read(context.Background(), registrationKeySession)
		if err != nil || !found || record.PrincipalRecorded || record.KeyThumbprint != rig.caller.JKT() {
			t.Fatalf("fixture: the failed registration did not leave the record cleared and keyed: %+v, %t, %v", record, found, err)
		}
		failing.Store(false)
		registerForContinuity(t, rig, continuityRegistration{rig.handler, eve, "eve-box", boxClaims("eve@example.com", "eve-box", eve), ""}, http.StatusForbidden)
		requireLeaderKey(t, rig, rig.caller.JKT(), lost, "another person changed the key of a record with no recorded principal")
		proof := registerForContinuity(t, rig, restore, http.StatusOK)
		if proof == "" {
			t.Fatal("the same person's retry after the failed registration got no registration proof")
		}
		requireLeaderKey(t, rig, restored.JKT(), proof, "the same person's retry did not record its key and proof")
	})
	t.Run("written by a listener that keeps no principal", func(t *testing.T) {
		rig := newRegistrationKeyRig(t)
		restored, eve := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
		lost := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "lost-box",
			boxClaims("ada@example.com", "lost-box", rig.caller), ""}, http.StatusOK)
		stripKnownRecordFields(t, rig, "principal", "principal_recorded", "scope", "key_principal", "key_principal_thumbprint")
		restore := continuityRegistration{rig.handler, restored, "restored-host", boxClaims("ada@example.com", "restored-host", restored), ""}
		for _, refused := range []continuityRegistration{
			{rig.handler, eve, "eve-box", boxClaims("eve@example.com", "eve-box", eve), ""},
			restore,
		} {
			registerForContinuity(t, rig, refused, http.StatusForbidden)
			requireLeaderKey(t, rig, rig.caller.JKT(), lost, "a registration without the key or proof changed a record whose key holder is unknown")
		}
		restore.proof = lost
		if proof := registerForContinuity(t, rig, restore, http.StatusOK); proof == "" {
			t.Fatal("the current proof did not move the key of a record whose key holder is unknown")
		}
	})
}

func stripKnownRecordFields(t *testing.T, rig *brokerRig, fields ...string) {
	t.Helper()
	editKnownRecord(t, rig, func(record map[string]json.RawMessage) {
		for _, field := range fields {
			delete(record, field)
		}
	})
}
