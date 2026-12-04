package cipherfake

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

// Answer describes one distinct HTTP answer shape written by the fake broker: the id of its row in
// testdata/answer-inventory.tsv, the route as the real broker names it, its status and what its
// body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file to each other, and
// every row's id to the test that brings the answer about: a contract row's to
// TestTheFakeAnswersAsTheBrokerDoes (conformance_test.go), a fake-only row's to fake_test.go.
type Answer = fakeanswers.Answer

// The routes of the rows below, as the real broker names them.
const (
	routePending             = "GET /v1/pending"
	routeGrants              = "GET /v1/grants"
	routeLauncherCredentials = "GET /v1/launcher-credentials"
	routeMetadata            = "GET /.well-known/oauth-authorization-server"
	routeIntrospect          = "POST /v1/oauth/introspect"
	routePersonSignIns       = "GET /v1/person-signins"
	routeRevokeSignIn        = "POST /v1/person-signins/{id}/revoke"
	routeLookup              = "POST /v1/machine-logins/lookup"
	routeDecide              = "POST /v1/credential-requests/{id}/approve or POST /v1/credential-requests/{id}/deny"
	routeApprove             = "POST /v1/credential-requests/{id}/approve"
	routeDeny                = "POST /v1/credential-requests/{id}/deny"
	routeDismiss             = "POST /v1/credential-requests/{id}/dismiss"
)

// fakeAnswers is every answer the fake writes, in the order of testdata/answer-inventory.tsv.
var fakeAnswers = []Answer{
	{ID: "pending-empty", Route: routePending, Status: http.StatusOK, Description: "{pending: []}: no row is seeded for ?approver=, none is in the ?state= values asked for, or every one is dismissed"},
	{ID: "pending-secret-request", Route: routePending, Status: http.StatusOK, Description: "{pending: [row]}, a secret request with approve_url, state pending and expires_at; the fixture's approver is stripped"},
	{ID: "pending-machine-login", Route: routePending, Status: http.StatusOK, Description: "a machine-login row (kind launcher_credential) with no approve_url"},
	{ID: "pending-secret-request-no-page", Route: routePending, Status: http.StatusOK, Description: "a secret-request row seeded with no approve_url"},
	{ID: "pending-expired", Route: routePending, Status: http.StatusOK, Description: "a row with state expired, listed after every pending row"},
	{ID: "pending-no-state", Route: routePending, Status: http.StatusOK, Description: "a row seeded with neither state nor expires_at, listed as pending with neither"},
	{ID: "pending-session-both", Route: routePending, Status: http.StatusOK, Description: "a row whose session names both its enrollment and its request"},
	{ID: "pending-session-request-only", Route: routePending, Status: http.StatusOK, Description: "a row whose session names its request alone"},
	{ID: "grants-empty", Route: routeGrants, Status: http.StatusOK, Description: "{grants: []}"},
	{ID: "grants-row", Route: routeGrants, Status: http.StatusOK, Description: "{grants: [row]} with every nullable member set; the fixture's listedFor is stripped"},
	{ID: "launcher-credentials-empty", Route: routeLauncherCredentials, Status: http.StatusOK, Description: "{credentials: []}"},
	{ID: "launcher-credentials-person-pod", Route: routeLauncherCredentials, Status: http.StatusOK, Description: "{credentials: [row]}, a person's pod login (person set); the fixture's listedFor is stripped"},
	{ID: "launcher-credentials-service", Route: routeLauncherCredentials, Status: http.StatusOK, Description: "a service's login, person null"},
	{ID: "metadata-device-grant", Route: routeMetadata, Status: http.StatusOK, Description: "the RFC 8414 document at the fake's own origin, with the device grant and scopes_supported"},
	{ID: "metadata-no-device-grant", Route: routeMetadata, Status: http.StatusOK, Description: "the RFC 8414 document with no device authorization endpoint, device code or scopes_supported"},
	{ID: "introspect-active", Route: routeIntrospect, Status: http.StatusOK, Description: "the introspection a fake-broker-token. token carries, or the one KnowToken told"},
	{ID: "introspect-inactive", Route: routeIntrospect, Status: http.StatusOK, Description: "{active: false} alone, for any other token or one that does not decode"},
	{ID: "person-signins-person-required", Route: routePersonSignIns, Status: http.StatusBadRequest, Description: "{code: PERSON_REQUIRED, error}: no ?person="},
	{ID: "person-signins-empty", Route: routePersonSignIns, Status: http.StatusOK, Description: "{signins: []}"},
	{ID: "person-signins-row", Route: routePersonSignIns, Status: http.StatusOK, Description: "{signins: [row]}; the fixture's person is stripped"},
	{ID: "person-signin-revoke-not-found", Route: routeRevokeSignIn, Status: http.StatusNotFound, Description: "{code: NOT_FOUND, error}: no sign-in of the body's person has that id"},
	{ID: "person-signin-revoked", Route: routeRevokeSignIn, Status: http.StatusOK, Description: "{state: revoked, tokens_ended: 1}"},
	{ID: "lookup-code-required", Route: routeLookup, Status: http.StatusBadRequest, Description: "{code: CODE_REQUIRED, error}"},
	{ID: "lookup-no-such-code", Route: routeLookup, Status: http.StatusNotFound, Description: "{code: NO_SUCH_CODE, error}"},
	{ID: "lookup-browser-sign-in-required", Route: routeLookup, Status: http.StatusForbidden, Description: "{code: BROWSER_SIGN_IN_REQUIRED, error}: a box-approve code without Dispatch-Approver-Browser: true"},
	{ID: "lookup-machine-login-pending", Route: routeLookup, Status: http.StatusOK, Description: "the record of an undecided machine login"},
	{ID: "lookup-machine-login-expired", Route: routeLookup, Status: http.StatusOK, Description: "an undecided record past its expires_at: state expired, decided null"},
	{ID: "lookup-machine-login-approved", Route: routeLookup, Status: http.StatusOK, Description: "a machine login after its approval: decided {at, credential_id: cred-<record_id>, event}"},
	{ID: "lookup-machine-login-denied", Route: routeLookup, Status: http.StatusOK, Description: "a machine login after its denial: decided {at, credential_id: null, event}"},
	{ID: "lookup-box-approve-pending", Route: routeLookup, Status: http.StatusOK, Description: "an undecided box-approve record, read with the browser header"},
	{ID: "lookup-box-approve-revoked", Route: routeLookup, Status: http.StatusOK, Description: "a pending box-approve record whose seeded sign-in is gone: state revoked"},
	{ID: "lookup-box-approve-decided", Route: routeLookup, Status: http.StatusOK, Description: "a decided box-approve record: decided {at, credential_id: null, event}"},
	{ID: "decide-not-found", Route: routeDecide, Status: http.StatusNotFound, Description: "{code: NOT_FOUND, error}: no seeded machine login has the id"},
	{ID: "decide-browser-sign-in-required", Route: routeDecide, Status: http.StatusForbidden, Description: "{code: BROWSER_SIGN_IN_REQUIRED, error}: a box-approve record decided without the browser header"},
	{ID: "decide-code-required", Route: routeDecide, Status: http.StatusBadRequest, Description: "{code: CODE_REQUIRED, error}: a box-approve decision with no code"},
	{ID: "decide-code-mismatch", Route: routeDecide, Status: http.StatusForbidden, Description: "{code: CODE_MISMATCH, error}: a box-approve decision with another code"},
	{ID: "decide-not-approver", Route: routeDecide, Status: http.StatusForbidden, Description: "{code: NOT_APPROVER, error}: the body's approver is not the record's, which is not anyone"},
	{ID: "decide-record-terminal", Route: routeDecide, Status: http.StatusConflict, Description: "{code: RECORD_TERMINAL, error}: a box-approve record not pending, or a machine login past its deadline undecided"},
	{ID: "approve-scopes-required", Route: routeApprove, Status: http.StatusBadRequest, Description: "{code: SCOPES_REQUIRED, error}: a box-approve approval whose scopes is not [approve]"},
	{ID: "approve-machine-login", Route: routeApprove, Status: http.StatusOK, Description: "{credential_id: cred-<record_id>, state: approved}"},
	{ID: "approve-box-approve", Route: routeApprove, Status: http.StatusOK, Description: "{credential_id: null, state: approved}"},
	{ID: "deny", Route: routeDeny, Status: http.StatusOK, Description: "{state: denied}"},
	{ID: "dismiss-approver-required", Route: routeDismiss, Status: http.StatusBadRequest, Description: "{code: APPROVER_REQUIRED, error}"},
	{ID: "dismiss-not-found", Route: routeDismiss, Status: http.StatusNotFound, Description: "{code: NOT_FOUND, error}: no seeded pending row has the id"},
	{ID: "dismiss-not-approver", Route: routeDismiss, Status: http.StatusForbidden, Description: "{code: NOT_APPROVER, error}"},
	{ID: "dismiss-record-pending", Route: routeDismiss, Status: http.StatusConflict, Description: "{code: RECORD_PENDING, error}: the row can still be decided"},
	{ID: "dismissed", Route: routeDismiss, Status: http.StatusOK, Description: "{dismissed_at, dismissed_by, record_id}; a second dismissal answers the first one's values"},
	{ID: "control-put-pending", Route: "PUT /__fixture/pending", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-grants", Route: "PUT /__fixture/grants", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-launcher-credentials", Route: "PUT /__fixture/launcher-credentials", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-machine-logins", Route: "PUT /__fixture/machine-logins", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-signins", Route: "PUT /__fixture/signins", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-get-decisions-empty", Route: "GET /__fixture/decisions", Status: http.StatusOK, Description: "[]"},
	{ID: "control-get-decisions-plain", Route: "GET /__fixture/decisions", Status: http.StatusOK, Description: "[{action, browserHeader: null, recordId, scopes: null}]"},
	{ID: "control-get-decisions-browser-and-scopes", Route: "GET /__fixture/decisions", Status: http.StatusOK, Description: `[{action, browserHeader: "true", recordId, scopes: [...]}]`},
	{ID: "control-get-decisions-browser-only", Route: "GET /__fixture/decisions", Status: http.StatusOK, Description: `[{action, browserHeader: "true", recordId, scopes: null}]`},
	{ID: "control-get-decisions-scopes-only", Route: "GET /__fixture/decisions", Status: http.StatusOK, Description: "[{action, browserHeader: null, recordId, scopes: [...]}]"},
	{ID: "control-put-device-grant", Route: "PUT /__fixture/device-grant", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-reset", Route: "PUT /__fixture/reset", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "healthz", Route: "/healthz (any method)", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "catch-all-404", Route: "any other method and path", Status: http.StatusNotFound, Description: `{code: NOT_FOUND, error: "not found"}`},
	{ID: "control-invalid-body", Route: "PUT /__fixture/*", Status: http.StatusBadRequest, Description: "{code: INVALID_FIXTURE, error}: a control body that does not decode, the error naming an unknown member"},
}
