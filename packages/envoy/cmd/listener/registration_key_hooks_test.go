//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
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
	dispatch, tokenFile := dispatchsListener(t, rig.deps, rig.routes)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	conn := rig.deps.client.Connection()
	wire := watchCauseWire(t, conn.ConnectedUrl(), "$JS.API.STREAM.MSG.GET.>")
	wire.follows = []causeWireConn{{"listener registry connection", conn.PublishMsg}}
	read := func(query string) map[string]int {
		t.Helper()
		from := wire.sync(t)
		req := httptest.NewRequest(http.MethodGet, "/v1/registry/"+registrationKeySession+query, nil)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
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
