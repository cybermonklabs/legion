package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The routes module dispatch-identity holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-identity",
	"DELETE /api/v2/credential-grants/{id}",
	"DELETE /api/v2/machine-logins/{id}",
	"DELETE /api/v2/me/agent-tokens/{id}",
	"DELETE /api/v2/me/signins/{id}",
	"GET /api/v2/credential-grants",
	"GET /api/v2/credential-requests",
	"GET /api/v2/machine-logins",
	"GET /api/v2/me",
	"GET /api/v2/me/agent-tokens",
	"GET /api/v2/me/signins",
	"GET /api/v2/settings/credential-broker",
	"GET /api/v2/users",
	"PATCH /api/v2/me/agent-tokens/{id}",
	"POST /api/v2/machine-login-lookups",
	"POST /api/v2/me/agent-tokens",
	"PUT /api/v2/credential-requests/{id}/state",
)

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	// The one caller of each credential list needs no approver=me selector.
	"GET /api/v2/credential-requests":        {from: "GET /api/v1/credential-requests", target: "/api/v2/credential-requests", change: func(drive *rowDrive) { drive.status = http.StatusNotFound }},
	"GET /api/v2/credential-grants":          {from: "GET /api/v1/credential-grants", target: "/api/v2/credential-grants"},
	"GET /api/v2/machine-logins":             {from: "GET /api/v1/machine-logins"},
	"GET /api/v2/me/agent-tokens":            {from: "GET /api/v1/me/agent-tokens"},
	"GET /api/v2/users":                      {from: "GET /api/v1/users"},
	"GET /api/v2/me":                         {from: "GET /api/v1/whoami", target: "/api/v2/me"},
	"GET /api/v2/me/signins":                 {from: "GET /api/v1/signins", target: "/api/v2/me/signins"},
	"GET /api/v2/settings/credential-broker": {from: "GET /api/v1/credentials/capabilities", target: "/api/v2/settings/credential-broker"},
})

var _ = AddCredentialCreationRows(map[string][]string{
	"POST /api/v2/me/agent-tokens":               nil,
	"PATCH /api/v2/me/agent-tokens/{id}":         nil,
	"POST /api/v2/machine-login-lookups":         nil,
	"PUT /api/v2/credential-requests/{id}/state": {"approved", "denied"},
})

var _ = AddV2BrokerCalls(map[string][]brokerCall{
	"GET /api/v2/credential-grants":              {brokerGrantsCall},
	"DELETE /api/v2/credential-grants/{id}":      {brokerRevokeGrantCall},
	"GET /api/v2/credential-requests":            {brokerPendingCall},
	"PUT /api/v2/credential-requests/{id}/state": {brokerDecisionCall, brokerDismissalCall, brokerLookupCall},
	"POST /api/v2/machine-login-lookups":         {brokerLookupCall},
	"GET /api/v2/machine-logins":                 {brokerMachineLoginsCall},
	"DELETE /api/v2/machine-logins/{id}":         {brokerRevokeMachineLoginCall},
	"GET /api/v2/me/signins":                     {brokerSignInsCall},
	"DELETE /api/v2/me/signins/{id}":             {brokerRevokeSignInCall},
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/credential-grants":   "the agent-secrets broker",
	"GET /api/v2/credential-requests": "the agent-secrets broker",
	"GET /api/v2/machine-logins":      "the agent-secrets broker",
	"GET /api/v2/me/signins":          "the agent-secrets broker",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/credential-grants": {
		{Name: "the broker's refusal of the approver", Change: brokerRefuses(http.MethodGet, "/v1/grants", "APPROVER_REQUIRED", http.StatusBadRequest), Code: apicode.ApproverRequired},
	},
	"DELETE /api/v2/credential-grants/{id}": {
		{Name: "a grant the broker saw move", Change: brokerRefuses(http.MethodPost, "/v1/grants/{id}/revoke-by-approver", "GRANT_MOVING", http.StatusConflict), Code: apicode.GrantMoving},
		{Name: "a code of the broker's the route does not declare", Change: brokerRefuses(http.MethodPost, "/v1/grants/{id}/revoke-by-approver", "GRANT_SHIFTING", http.StatusConflict), Code: apicode.AgentSecretsRefusalUndeclared},
	},
	"GET /api/v2/credential-requests": {
		{Name: "the broker's refusal of the states", Change: brokerRefuses(http.MethodGet, "/v1/pending", "STATE_INPUT", http.StatusBadRequest), Code: apicode.StateInput},
	},
	"PUT /api/v2/credential-requests/{id}/state": {
		{Name: "a code that is not the login's", Change: brokerRefuses(http.MethodPost, "/v1/credential-requests/{id}/approve", "CODE_MISMATCH", http.StatusForbidden), Code: apicode.CodeMismatch},
		{Name: "a secret request, decided on the broker's page", Change: brokerAnswers(http.MethodPost, "/v1/credential-requests/{id}/approve", http.StatusForbidden, map[string]string{
			"code": "DECIDE_ON_BROKER_PAGE", "error": "decide it on the broker's page", "approve_url": "https://secrets.example.com/approve/tour", "answer_id": "tour-broker-answer",
		}), Code: apicode.DecideOnBrokerPage},
	},
	"POST /api/v2/machine-login-lookups": {
		{Name: "a code no machine login has", Change: brokerRefuses(http.MethodPost, "/v1/machine-logins/lookup", "NO_SUCH_CODE", http.StatusNotFound), Code: apicode.NoSuchCode},
	},
	"GET /api/v2/machine-logins": {
		{Name: "Dispatch's own account, which the broker does not list", Change: brokerRefuses(http.MethodGet, "/v1/launcher-credentials", "ACCOUNT_NOT_LISTED", http.StatusForbidden), Code: apicode.AccountNotListed},
	},
	"DELETE /api/v2/machine-logins/{id}": {
		{Name: "a machine login the caller did not approve", Change: brokerRefuses(http.MethodPost, "/v1/launcher-credentials/{id}/revoke-by-approver", "NOT_APPROVER", http.StatusForbidden), Code: apicode.NotApprover},
	},
	"GET /api/v2/me/signins": {
		{Name: "the broker's refusal of the person", Change: brokerRefuses(http.MethodGet, "/v1/person-signins", "PERSON_REQUIRED", http.StatusBadRequest), Code: apicode.PersonRequired},
	},
	"DELETE /api/v2/me/signins/{id}": {
		{Name: "a sign-in id the broker refuses", Change: brokerRefuses(http.MethodPost, "/v1/person-signins/{id}/revoke", "SIGNIN_ID_INPUT", http.StatusBadRequest), Code: apicode.SigninIDInput},
		{Name: "Dispatch's own account, past the broker's rate", Change: brokerRefuses(http.MethodPost, "/v1/person-signins/{id}/revoke", "RATE_LIMITED", http.StatusTooManyRequests), Code: apicode.RateLimited},
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v2/credential-grants", class: noVersion, handler: "(*server).listCredentialGrantsV2"},
	{route: "GET /api/v2/credential-requests", class: noVersion, handler: "(*server).listCredentialRequestsV2"},
	{route: "GET /api/v2/machine-logins", class: noVersion, handler: "(*server).listMachineLoginsV2"},
	{route: "GET /api/v2/me", class: noVersion, handler: "(*server).getMeV2"},
	{route: "GET /api/v2/me/agent-tokens", class: noVersion, handler: "(*server).listAgentTokensV2"},
	{route: "GET /api/v2/me/signins", class: noVersion, handler: "(*server).listSignInsV2"},
	{route: "GET /api/v2/settings/credential-broker", class: noVersion, handler: "(*server).getCredentialCapabilities"},
	{route: "GET /api/v2/users", class: noVersion, handler: "(*server).listUsersV2"},
})

var _ = AddTourSteps("me", meTourSteps)

// meTourSteps are the route tour's steps of the caller's own identity and the credential routes:
// GET /api/v2/me for a person and for a bearer, the agent tokens, and a credential request's
// approve, its deny, and the decision the broker already holds.
func meTourSteps() []tourStep {
	alice := tourPerson("alice")
	tokenMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AgentTokenNotFound}}
	onToken := func(body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.agentToken(t)}, Body: body, As: alice}
		}
	}
	return append([]tourStep{
		{
			Method: http.MethodGet, Pattern: "/me", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/me", Name: "a person's token", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest { return tourRequest{As: tourBearer(tour.personToken)} },
		},
		{
			Method: http.MethodGet, Pattern: "/me/agent-tokens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.agentToken(t)
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/me/agent-tokens", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"name": "a token the tour mints", "scopes": []string{model.ScopePerson}}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/me/agent-tokens/{id}", Status: http.StatusNoContent,
			Setup: onToken(nil), Missing: tokenMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/me/agent-tokens/{id}", Status: http.StatusOK,
			Setup: onToken(map[string]any{"scopes": []string{model.ScopePerson}}), Missing: tokenMissing,
		},
	}, credentialTourSteps()...)
}

// credentialTourSteps are the steps of the credential routes, each against the tour's secrets
// broker, which a step's setup tells what to answer: a list's rows, a record a code selects, and
// the broker's own 404 for the id a missing-objects send names.
func credentialTourSteps() []tourStep {
	alice := tourPerson("alice")
	brokerMissing := func(path, value string) func(*routeTour) {
		return func(tour *routeTour) {
			tour.secrets.answer(http.MethodPost, path, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no such " + value})
		}
	}
	onID := func(missing func(*routeTour)) func(*testing.T, *routeTour) tourRequest {
		return func(_ *testing.T, tour *routeTour) tourRequest {
			missing(tour)
			return tourRequest{Path: map[string]string{"id": uuid.NewString()}, As: alice}
		}
	}
	// decide tells the broker what a credential request the code selects holds - its id, its state
	// and its approver - and what to answer its approve and its deny, and answers the request that
	// moves it to state.
	decide := func(state, holds string) func(*testing.T, *routeTour) tourRequest {
		return func(_ *testing.T, tour *routeTour) tourRequest {
			record := "tour-record-" + uuid.NewString()
			tour.secrets.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, tourLoginRecord(record, holds))
			tour.secrets.answer(http.MethodPost, "/v1/credential-requests/"+record+"/approve", http.StatusOK,
				map[string]any{"credential_id": "tour-credential", "state": "approved"})
			tour.secrets.answer(http.MethodPost, "/v1/credential-requests/"+record+"/deny", http.StatusOK, map[string]any{"state": "denied"})
			brokerMissing("/v1/credential-requests/no-such-request/"+map[string]string{"approved": "approve", "denied": "deny"}[state],
				"credential request")(tour)
			return tourRequest{Path: map[string]string{"id": record}, Body: map[string]any{"state": state, "code": "ABCD-1234"}, As: alice}
		}
	}
	// dismiss tells the broker what to answer the dismissal of an expired request - the
	// dismissal it records, which a second dismissal answers again as it stands - and answers the
	// request that dismisses it.
	dismiss := func(_ *testing.T, tour *routeTour) tourRequest {
		record := "tour-record-" + uuid.NewString()
		tour.secrets.answer(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss", http.StatusOK, map[string]any{
			"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z",
		})
		brokerMissing("/v1/credential-requests/no-such-request/dismiss", "credential request")(tour)
		return tourRequest{Path: map[string]string{"id": record}, Body: map[string]any{"state": "dismissed"}, As: alice}
	}
	requestMissing := []tourMissing{{Param: "id", Value: "no-such-request", Code: apicode.CredentialRequestNotFound}}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/credential-grants", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				tour.secrets.answer(http.MethodGet, "/v1/grants", http.StatusOK, map[string]any{"grants": []map[string]any{
					{"grant_id": "tour-grant-1", "granted": "automatic", "names": []string{"TOUR_SECRET"}, "approver": "alice"},
					{"grant_id": "tour-grant-2", "granted": "approval", "names": []string{"TOUR_SECRET"}, "approver": "alice"},
				}})
				return tourRequest{Query: url.Values{"limit": {"1"}, "offset": {"1"}}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/credential-grants/{id}", Status: http.StatusNoContent,
			Setup:   onID(brokerMissing("/v1/grants/no-such-grant/revoke-by-approver", "grant")),
			Missing: []tourMissing{{Param: "id", Value: "no-such-grant", Code: apicode.CredentialGrantNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/credential-requests", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				tour.secrets.answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []map[string]any{
					{"record_id": "tour-record", "kind": "launcher_credential", "identifiers": []string{"tour-host"}, "session": map[string]any{}},
				}})
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Status: http.StatusOK,
			Setup: decide("approved", "pending"), Missing: requestMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Name: "denied", Status: http.StatusOK,
			Setup: decide("denied", "pending"), Missing: requestMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Name: "approved already by its approver",
			Status: http.StatusOK, Setup: decide("approved", "approved"),
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Name: "dismissed", Status: http.StatusOK,
			Setup: dismiss, Missing: requestMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/machine-login-lookups", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				tour.secrets.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK,
					tourLoginRecord("tour-record-"+uuid.NewString(), "pending"))
				return tourRequest{Body: map[string]any{"code": "ABCD-1234"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/machine-logins", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				tour.secrets.answer(http.MethodGet, "/v1/launcher-credentials", http.StatusOK,
					wire.LauncherCredentialsResponse{Credentials: tourMachineLogins("alice")})
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/machine-logins/{id}", Status: http.StatusNoContent,
			Setup:   onID(brokerMissing("/v1/launcher-credentials/no-such-login/revoke-by-approver", "machine login")),
			Missing: []tourMissing{{Param: "id", Value: "no-such-login", Code: apicode.MachineLoginNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/signins", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodDelete, Pattern: "/me/signins/{id}", Status: http.StatusOK,
			Setup:   onID(brokerMissing("/v1/person-signins/no-such-signin/revoke", "sign-in")),
			Missing: []tourMissing{{Param: "id", Value: "no-such-signin", Code: apicode.SigninNotFound}},
		},
	}
}

var _ = AddTourSteps("misc-identity", miscIdentityTourSteps)

// miscIdentityTourSteps is the route tour's step of the users.
func miscIdentityTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/users", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"5"}}),
		},
	}
}

var _ = AddTourSteps("projects-identity", projectsIdentityTourSteps)

// projectsIdentityTourSteps is the route tour's step of the credential broker's settings.
func projectsIdentityTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/settings/credential-broker", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
	}
}
