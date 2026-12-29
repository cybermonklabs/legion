//go:build testhooks

package api

import (
	"context"
	"maps"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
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

func brokerCreateProofFixtures(routes []apiRoute) []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range routes {
		if !keyedMethod(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		var v2 bool
		switch name {
		case "POST /api/v1/credential-requests/{id}/approve":
		case "PUT /api/v2/credential-requests/{id}/state":
			v2 = true
		default:
			continue
		}
		fields := []string{"credential_id"}
		if v2 {
			fields = append(fields, "record_id")
		}
		fixtures = append(fixtures, createProofFixture{
			Route: name, Variant: "real-broker-launcher-credential", Status: http.StatusOK,
			SetupExternal: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest, func(*testing.T) []createProofRow) {
				return brokerCreateProofSetup(t, v2)
			},
			ExternalPrimary: []string{"broker.launcher_credentials"},
			AckRowFields:    fields,
			Change:          brokerCreateProofChangedCode,
			Source:          "contract_test.go: newContractRig/startMachineLogin; cipher/machine/machine.go: ApplyDecision; cipher/enroll/enroll.go: MintLauncherCredentialTx",
			EventAbsence:    "approveCredentialRecord and putCredentialRequestStateV2 relay the broker without appending a Dispatch event; the broker commits launcher_credentials and credential_request_events together in machine.Service.ApplyDecision",
			NaturalIdentity: "machine.Service.ApplyDecision refuses an already terminal record; that natural terminal approval is not an unkeyed duplicate control",
		})
	}
	return fixtures
}

func brokerCreateProofSetup(t *testing.T, v2 bool) (*routeTour, tourRequest, func(*testing.T) []createProofRow) {
	t.Helper()
	for _, name := range []string{brokerstoretest.DatabaseURLEnv, storetest.DatabaseURLEnv} {
		if os.Getenv(name) == "" {
			t.Fatalf("the real broker keyed-create proof requires %s", name)
		}
	}
	rig := newContractRig(t)
	machineKey := contractSigningKey(t)
	compact, err := record.Sign(machineKey, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "keyed-create-proof-host"}},
		"", contractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("sign the machine-login request: %v", err)
	}
	code, recordID := rig.startMachineLogin(t, machineKey, compact, contractApprover)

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
	body := map[string]any{"code": code}
	if v2 {
		body["state"] = "approved"
	}
	request := tourRequest{
		Path: map[string]string{"id": recordID}, Body: body, As: tourPerson(contractApprover),
	}

	var approved *createProofRow
	var approvedCounts [4]int64
	observe := func(t *testing.T) []createProofRow {
		t.Helper()
		var kind, approver string
		var counts [4]int64
		if err := rig.brokerStore.Pool.QueryRow(t.Context(), `
			select kind, approver,
			 (select count(*) from credential_requests),
			 (select count(*) from launcher_credentials),
			 (select count(*) from credential_request_events),
			 (select count(*) from audit)
			from credential_requests where id = $1`, recordID).
			Scan(&kind, &approver, &counts[0], &counts[1], &counts[2], &counts[3]); err != nil {
			t.Fatalf("read broker request linkage: %v", err)
		}
		if kind != "launcher_credential" || approver != contractApprover || counts[0] != 1 {
			t.Fatalf("broker request %s: launcher-kind=%v expected-approver=%v request-count=%d", recordID, kind == "launcher_credential", approver == contractApprover, counts[0])
		}
		if counts[1] == 0 {
			if counts[2] != 0 || approved != nil {
				t.Fatalf("broker request %s has no credential: terminal-events=%d previously-approved=%v", recordID, counts[2], approved != nil)
			}
			return nil
		}
		if counts[1] != 1 || counts[2] != 1 {
			t.Fatalf("broker request %s: credential-count=%d terminal-event-count=%d, want one each", recordID, counts[1], counts[2])
		}
		var credentialID, linkedRecord, event, eventCredential string
		var credentialOperator, live, eventApprover, eventActor bool
		var eventID int64
		var expires time.Time
		if err := rig.brokerStore.Pool.QueryRow(t.Context(), `
			select c.id::text, c.record_id, coalesce(c.operator = $2, false),
			 c.revoked_at is null, c.expires_at,
			 e.id, e.event, e.credential_id, coalesce(e.login = $2, false), e.actor = $3
			from launcher_credentials c
			join credential_requests r on r.id = c.record_id
			join credential_request_events e on e.record_id = r.id
			where r.id = $1`, recordID, contractApprover, record.HumanActor(contractApprover)).
			Scan(&credentialID, &linkedRecord, &credentialOperator, &live, &expires,
				&eventID, &event, &eventCredential, &eventApprover, &eventActor); err != nil {
			t.Fatalf("read broker credential and terminal approval linkage: %v", err)
		}
		if credentialID == "" || linkedRecord != recordID || eventCredential != credentialID ||
			event != "approved" || !credentialOperator || !live || !eventApprover || !eventActor || eventID <= 0 {
			t.Fatalf("broker approval linkage for request %s: credential=%s linked-record=%s event=%s event-credential=%s event-id=%d operator-matches=%v live=%v approver-matches=%v actor-matches=%v",
				recordID, credentialID, linkedRecord, event, eventCredential, eventID, credentialOperator, live, eventApprover, eventActor)
		}
		row := createProofRow{
			Table: "broker.launcher_credentials", Identity: credentialID,
			Key: map[string]any{"id": credentialID},
			Body: map[string]any{
				"credential_id": credentialID, "record_id": linkedRecord, "state": event,
				"approval_event_id": strconv.FormatInt(eventID, 10), "expires_at": expires.UTC().Format(time.RFC3339Nano),
			},
		}
		if approved == nil {
			approved, approvedCounts = &row, counts
			t.Logf("keyed-broker-create-evidence record_id=%s credential_id=%s terminal_event_id=%d terminal_state=approved credential_count=%d terminal_event_count=%d",
				recordID, credentialID, eventID, counts[1], counts[2])
		} else if !reflect.DeepEqual(*approved, row) || approvedCounts != counts {
			t.Fatalf("broker approval changed after its first ACK: request=%s credential=%s counts-before=%v counts-after=%v", recordID, credentialID, approvedCounts, counts)
		}
		return []createProofRow{row}
	}
	return tour, request, observe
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
