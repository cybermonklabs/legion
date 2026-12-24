package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

var _ = AddSightBlindExempt(map[string]string{
	"GET /api/v2/credential-requests": "a credential request names a machine and the person asked, never a project's row",
})

var _ = AddTourSteps("misc-identity", miscIdentityTourSteps)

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

func projectsIdentityTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/settings/credential-broker", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
	}
}

var _ = AddTourSteps("me", meTourSteps)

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
