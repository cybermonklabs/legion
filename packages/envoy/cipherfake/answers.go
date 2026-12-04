package cipherfake

import "net/http"

// Answer describes one distinct HTTP answer shape written by the fake broker: the id of its row in
// testdata/answer-inventory.tsv, the route as the real broker names it, its status and what its
// body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file to each other, and
// every row's id to the test that brings the answer about: a contract row's to
// TestTheFakeAnswersAsTheBrokerDoes (conformance_test.go), a fake-only row's to fake_test.go.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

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
	{"pending-empty", routePending, http.StatusOK, "{pending: []}: no row is seeded for ?approver=, none is in the ?state= values asked for, or every one is dismissed"},
	{"pending-secret-request", routePending, http.StatusOK, "{pending: [row]}, a secret request with approve_url, state pending and expires_at; the fixture's approver is stripped"},
	{"pending-machine-login", routePending, http.StatusOK, "a machine-login row (kind launcher_credential) with no approve_url"},
	{"pending-secret-request-no-page", routePending, http.StatusOK, "a secret-request row seeded with no approve_url"},
	{"pending-expired", routePending, http.StatusOK, "a row with state expired, listed after every pending row"},
	{"pending-no-state", routePending, http.StatusOK, "a row seeded with neither state nor expires_at, listed as pending with neither"},
	{"pending-session-both", routePending, http.StatusOK, "a row whose session names both its enrollment and its request"},
	{"pending-session-request-only", routePending, http.StatusOK, "a row whose session names its request alone"},
	{"grants-empty", routeGrants, http.StatusOK, "{grants: []}"},
	{"grants-row", routeGrants, http.StatusOK, "{grants: [row]} with every nullable member set; the fixture's listedFor is stripped"},
	{"launcher-credentials-empty", routeLauncherCredentials, http.StatusOK, "{credentials: []}"},
	{"launcher-credentials-person-pod", routeLauncherCredentials, http.StatusOK, "{credentials: [row]}, a person's pod login (person set); the fixture's listedFor is stripped"},
	{"launcher-credentials-service", routeLauncherCredentials, http.StatusOK, "a service's login, person null"},
	{"metadata-device-grant", routeMetadata, http.StatusOK, "the RFC 8414 document at the fake's own origin, with the device grant and scopes_supported"},
	{"metadata-no-device-grant", routeMetadata, http.StatusOK, "the RFC 8414 document with no device authorization endpoint, device code or scopes_supported"},
	{"introspect-active", routeIntrospect, http.StatusOK, "the introspection a fake-broker-token. token carries, or the one KnowToken told"},
	{"introspect-inactive", routeIntrospect, http.StatusOK, "{active: false} alone, for any other token or one that does not decode"},
	{"person-signins-person-required", routePersonSignIns, http.StatusBadRequest, "{code: PERSON_REQUIRED, error}: no ?person="},
	{"person-signins-empty", routePersonSignIns, http.StatusOK, "{signins: []}"},
	{"person-signins-row", routePersonSignIns, http.StatusOK, "{signins: [row]}; the fixture's person is stripped"},
	{"person-signin-revoke-not-found", routeRevokeSignIn, http.StatusNotFound, "{code: NOT_FOUND, error}: no sign-in of the body's person has that id"},
	{"person-signin-revoked", routeRevokeSignIn, http.StatusOK, "{state: revoked, tokens_ended: 1}"},
	{"lookup-code-required", routeLookup, http.StatusBadRequest, "{code: CODE_REQUIRED, error}"},
	{"lookup-no-such-code", routeLookup, http.StatusNotFound, "{code: NO_SUCH_CODE, error}"},
	{"lookup-browser-sign-in-required", routeLookup, http.StatusForbidden, "{code: BROWSER_SIGN_IN_REQUIRED, error}: a box-approve code without Dispatch-Approver-Browser: true"},
	{"lookup-machine-login-pending", routeLookup, http.StatusOK, "the record of an undecided machine login"},
	{"lookup-machine-login-expired", routeLookup, http.StatusOK, "an undecided record past its expires_at: state expired, decided null"},
	{"lookup-machine-login-approved", routeLookup, http.StatusOK, "a machine login after its approval: decided {at, credential_id: cred-<record_id>, event}"},
	{"lookup-machine-login-denied", routeLookup, http.StatusOK, "a machine login after its denial: decided {at, credential_id: null, event}"},
	{"lookup-box-approve-pending", routeLookup, http.StatusOK, "an undecided box-approve record, read with the browser header"},
	{"lookup-box-approve-revoked", routeLookup, http.StatusOK, "a pending box-approve record whose seeded sign-in is gone: state revoked"},
	{"lookup-box-approve-decided", routeLookup, http.StatusOK, "a decided box-approve record: decided {at, credential_id: null, event}"},
	{"decide-not-found", routeDecide, http.StatusNotFound, "{code: NOT_FOUND, error}: no seeded machine login has the id"},
	{"decide-browser-sign-in-required", routeDecide, http.StatusForbidden, "{code: BROWSER_SIGN_IN_REQUIRED, error}: a box-approve record decided without the browser header"},
	{"decide-code-required", routeDecide, http.StatusBadRequest, "{code: CODE_REQUIRED, error}: a box-approve decision with no code"},
	{"decide-code-mismatch", routeDecide, http.StatusForbidden, "{code: CODE_MISMATCH, error}: a box-approve decision with another code"},
	{"decide-not-approver", routeDecide, http.StatusForbidden, "{code: NOT_APPROVER, error}: the body's approver is not the record's, which is not anyone"},
	{"decide-record-terminal", routeDecide, http.StatusConflict, "{code: RECORD_TERMINAL, error}: a box-approve record not pending, or a machine login past its deadline undecided"},
	{"approve-scopes-required", routeApprove, http.StatusBadRequest, "{code: SCOPES_REQUIRED, error}: a box-approve approval whose scopes is not [approve]"},
	{"approve-machine-login", routeApprove, http.StatusOK, "{credential_id: cred-<record_id>, state: approved}"},
	{"approve-box-approve", routeApprove, http.StatusOK, "{credential_id: null, state: approved}"},
	{"deny", routeDeny, http.StatusOK, "{state: denied}"},
	{"dismiss-approver-required", routeDismiss, http.StatusBadRequest, "{code: APPROVER_REQUIRED, error}"},
	{"dismiss-not-found", routeDismiss, http.StatusNotFound, "{code: NOT_FOUND, error}: no seeded pending row has the id"},
	{"dismiss-not-approver", routeDismiss, http.StatusForbidden, "{code: NOT_APPROVER, error}"},
	{"dismiss-record-pending", routeDismiss, http.StatusConflict, "{code: RECORD_PENDING, error}: the row can still be decided"},
	{"dismissed", routeDismiss, http.StatusOK, "{dismissed_at, dismissed_by, record_id}; a second dismissal answers the first one's values"},
	{"control-put-pending", "PUT /__fixture/pending", http.StatusOK, "{ok: true}"},
	{"control-put-grants", "PUT /__fixture/grants", http.StatusOK, "{ok: true}"},
	{"control-put-launcher-credentials", "PUT /__fixture/launcher-credentials", http.StatusOK, "{ok: true}"},
	{"control-put-machine-logins", "PUT /__fixture/machine-logins", http.StatusOK, "{ok: true}"},
	{"control-put-signins", "PUT /__fixture/signins", http.StatusOK, "{ok: true}"},
	{"control-get-decisions-empty", "GET /__fixture/decisions", http.StatusOK, "[]"},
	{"control-get-decisions-plain", "GET /__fixture/decisions", http.StatusOK, "[{action, browserHeader: null, recordId, scopes: null}]"},
	{"control-get-decisions-browser-and-scopes", "GET /__fixture/decisions", http.StatusOK, `[{action, browserHeader: "true", recordId, scopes: [...]}]`},
	{"control-get-decisions-browser-only", "GET /__fixture/decisions", http.StatusOK, `[{action, browserHeader: "true", recordId, scopes: null}]`},
	{"control-get-decisions-scopes-only", "GET /__fixture/decisions", http.StatusOK, "[{action, browserHeader: null, recordId, scopes: [...]}]"},
	{"control-put-device-grant", "PUT /__fixture/device-grant", http.StatusOK, "{ok: true}"},
	{"control-put-reset", "PUT /__fixture/reset", http.StatusOK, "{ok: true}"},
	{"healthz", "/healthz (any method)", http.StatusOK, "{ok: true}"},
	{"catch-all-404", "any other method and path", http.StatusNotFound, `{code: NOT_FOUND, error: "not found"}`},
	{"control-invalid-body", "PUT /__fixture/*", http.StatusBadRequest, "{code: INVALID_FIXTURE, error}: a control body that does not decode, the error naming an unknown member"},
}
