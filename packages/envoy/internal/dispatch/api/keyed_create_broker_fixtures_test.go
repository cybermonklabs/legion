//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func brokerCreateProofFixtures() []createProofFixture {
	const relayed = "Dispatch relays the call to the broker and appends no event; the broker keeps its own history"
	var fixtures []createProofFixture
	for _, route := range []string{"POST /api/v1/credential-requests/{id}/approve", "PUT /api/v2/credential-requests/{id}/state"} {
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: "real-broker-launcher-credential", Arm: "approved", Status: http.StatusOK,
			Stores: map[string]int{"broker.launcher_credentials": 1}, EventAbsence: relayed,
			Change: brokerCreateProofChangedCode,
			SetupBroker: brokerCreateProofCall(route, "approved", func(t *testing.T, rig *contractRig) (string, map[string]any) {
				code, id := rig.pendingMachineLogin(t)
				return id, map[string]any{"code": code}
			}),
		})
	}
	for _, route := range []string{"POST /api/v1/credential-requests/{id}/dismiss", "PUT /api/v2/credential-requests/{id}/state"} {
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: "real-broker-expired-login-dismissed", Arm: "dismissed", Status: http.StatusOK,
			Stores: map[string]int{"broker.credential_request_dismissals": 1}, EventAbsence: relayed,
			SetupBroker: brokerCreateProofCall(route, "dismissed", func(t *testing.T, rig *contractRig) (string, map[string]any) {
				id, _ := rig.expiredMachineLogin(t, "keyed-create-expired-host", "BCDF-GHJK")
				return id, nil
			}),
		})
	}
	for _, route := range []string{"POST /api/v1/credential-grants/{id}/revoke", "DELETE /api/v2/credential-grants/{id}"} {
		for _, grant := range []struct {
			variant, reason string
			names           []string
			automatic       int
		}{
			{variant: "automatic-grant", names: []string{"AUTO_TOKEN"}, automatic: 1},
			{variant: "approved-grant-with-an-automatic-name", names: []string{"DEEL_API_KEY", "AUTO_TOKEN"}, automatic: 1},
			{variant: "approved-grant-without-an-automatic-name", names: []string{"DEEL_API_KEY"},
				reason: "a revoke withholds the names that the broker admitted by itself (revoke_approver.go: withhold), and a person decided every name of this request"},
		} {
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: "real-broker-" + grant.variant, Status: http.StatusOK, NoCreation: grant.reason,
				Stores: map[string]int{"broker.withheld_secrets": grant.automatic}, EventAbsence: relayed,
				SetupBroker: brokerCreateProofCall(route, "", func(t *testing.T, rig *contractRig) (string, map[string]any) {
					session := rig.newSession(t, contractApprover)
					requested := rig.request(t, session, "a grant that its operator ends", grant.names...)
					if requested.RecordID != nil {
						rig.approveOnBrokerPage(t, contractApprover, *requested.RecordID)
					}
					var automatic int
					if err := rig.brokerStore.Pool.QueryRow(t.Context(), `select count(*) from request_secrets where request_id::text = $1 and decision = $2`,
						requested.RequestID, policy.Automatic).Scan(&automatic); err != nil || automatic != grant.automatic {
						t.Fatalf("the request holds %d names that the broker admitted by itself (%v), want %d", automatic, err, grant.automatic)
					}
					return rig.grantOf(t, session, requested.RequestID), nil
				}),
			})
		}
	}
	return fixtures
}

func brokerExcludedCalls() []createProofFixture {
	denied := func(t *testing.T, rig *contractRig) (string, map[string]any) {
		code, id := rig.pendingMachineLogin(t)
		return id, map[string]any{"code": code}
	}
	lookedUp := func(t *testing.T, rig *contractRig) (string, map[string]any) {
		return "", map[string]any{"code": rig.unreadMachineLogin(t)}
	}
	loggedIn := func(t *testing.T, rig *contractRig) (string, map[string]any) {
		id, _ := rig.approveMachineLogin(t, contractApprover, "keyed-create-revoked-host")
		return id, nil
	}
	signedIn := func(t *testing.T, rig *contractRig) (string, map[string]any) {
		thumbprint, err := proof.Thumbprint(&contractSigningKey(t).PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		var id string
		if err := rig.brokerStore.Pool.QueryRow(t.Context(), `insert into person_signins (person, thumbprint, machine_account)
			values ($1, $2, 'keyed-create-box') returning id::text`, contractApprover, thumbprint).Scan(&id); err != nil {
			t.Fatalf("store a sign-in: %v", err)
		}
		return id, nil
	}
	var calls []createProofFixture
	for _, call := range []struct {
		route, arm string
		decisions  int
		status     int
		setup      func(*testing.T, *contractRig) (string, map[string]any)
	}{
		{"POST /api/v1/credential-requests/{id}/deny", "denied", 1, http.StatusOK, denied},
		{"PUT /api/v2/credential-requests/{id}/state", "denied", 1, http.StatusOK, denied},
		{"POST /api/v1/credential-requests/machine-lookup", "", 0, http.StatusOK, lookedUp},
		{"POST /api/v2/machine-login-lookups", "", 0, http.StatusOK, lookedUp},
		{"POST /api/v1/machine-logins/{id}/revoke", "", 0, http.StatusOK, loggedIn},
		{"DELETE /api/v2/machine-logins/{id}", "", 0, http.StatusNoContent, loggedIn},
		{"POST /api/v1/signins/{id}/revoke", "", 0, http.StatusOK, signedIn},
		{"DELETE /api/v2/me/signins/{id}", "", 0, http.StatusOK, signedIn},
	} {
		calls = append(calls, createProofFixture{
			Route: call.route, Variant: "real-broker", Arm: call.arm, Status: call.status,
			SetupBroker: brokerCreateProofCall(call.route, call.arm, call.setup),
			Stores:      map[string]int{"broker.person_signins": 0, "broker.credential_request_events": call.decisions},
		})
	}
	return calls
}

func brokerCreateProofCall(route, state string, setup func(*testing.T, *contractRig) (string, map[string]any)) func(*testing.T) (*routeTour, tourRequest, *pgxpool.Pool) {
	return func(t *testing.T) (*routeTour, tourRequest, *pgxpool.Pool) {
		t.Helper()
		rig, tour := brokerCreateProofRig(t)
		id, body := setup(t, rig)
		request := tourRequest{Path: map[string]string{"id": id}, As: tourPerson(contractApprover)}
		if strings.HasSuffix(route, "/state") {
			body = maps.Clone(body)
			if body == nil {
				body = map[string]any{}
			}
			body["state"] = state
		}
		if body != nil {
			request.Body = body
		}
		return tour, request, rig.brokerStore.Pool
	}
}

func (rig *contractRig) unreadMachineLogin(t *testing.T) string {
	t.Helper()
	key := contractSigningKey(t)
	compact, err := record.Sign(key, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "keyed-create-proof-host"}},
		"", contractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("sign the machine-login request: %v", err)
	}
	status, body := rig.deviceAuthorize(t, key, compact)
	var created struct {
		Code string `json:"user_code"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.Code == "" {
		t.Fatalf("open a machine login: %d %s (%v), want a user code", status, body, err)
	}
	return created.Code
}

func (rig *contractRig) pendingMachineLogin(t *testing.T) (code, id string) {
	t.Helper()
	code = rig.unreadMachineLogin(t)
	return code, rig.lookupMachineLogin(t, code, contractApprover).RecordID
}

func brokerCreateProofRig(t *testing.T) (*contractRig, *routeTour) {
	t.Helper()
	for _, name := range []string{brokerstoretest.DatabaseURLEnv, storetest.DatabaseURLEnv} {
		if os.Getenv(name) == "" {
			t.Fatalf("the real broker keyed-create proof requires %s", name)
		}
	}
	rig := newContractRig(t)

	database := storetest.Open(t)
	broker, documentClock := events.NewBroker(), clocktest.Held()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: testOrigins, Clock: documentClock,
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shutdown broker proof document service: %v", err)
		}
	})
	seedPeople(t, database, contractApprover)
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: headerIdentity(database), ServerURL: testServerURL,
		Docs: documents, Events: broker,
		AgentSecretsURL: rig.BrokerURL, AgentSecretsTokenFile: accountTokenFile(t, rig.dispatchToken),
	})
	if err != nil {
		t.Fatalf("new broker proof Dispatch dependencies: %v", err)
	}
	client := deps.AgentSecrets.HTTP
	client.Transport = oidc.NewArmedTransport(client.Transport, testwait.BoundArm(t), client.Timeout)
	client.Timeout = 0
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	registerQuietServerUntil(cleanupsOf(t), database, served, documents, documentClock, mux, false)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	tour := &routeTour{handler: mux, database: database, served: served}
	return rig, tour
}

func brokerCreateProofChangedCode(t *testing.T, request tourRequest) tourRequest {
	t.Helper()
	body, ok := request.Body.(map[string]any)
	if !ok {
		t.Fatal("the broker approval fixture needs an object body")
	}
	code, ok := body["code"].(string)
	if !ok || code == "" {
		t.Fatal("the broker approval fixture needs its valid machine-login code")
	}
	changed := strings.ToLower(strings.ReplaceAll(code, "-", ""))
	if changed == code || oauth.NormalizeUserCode(changed) != oauth.NormalizeUserCode(code) {
		t.Fatal("the broker approval body change must preserve the valid normalized code")
	}
	request.Body = maps.Clone(body)
	request.Body.(map[string]any)["code"] = changed
	return request
}
