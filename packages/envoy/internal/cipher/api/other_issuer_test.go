// other_issuer_test.go holds, for a broker of one issuer, each route's answer to a token of an
// issuer the broker does not trust.
package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// otherIssuerAnswers is each route's answer, "<status> <code>", to a sound-looking token of
// another issuer, the stranger, keyed "<method> <pattern>": every row of api.KeySetRoutes, which
// takes the token as its bearer, and the five routes that take one in the body (the token login,
// a pod's enrolment, its renewal, a pod-session registration's pod token and the token exchange).
// The account, service and edge-listener rows run on newTestServer, a broker of one bare issuer,
// with the stranger's token of the account the route takes; the operator rows run on newHoldRig.
// code is the answer's "code", else its "error", the field the NATS writer hold and the token
// endpoint name their refusal in.
func otherIssuerAnswers(t *testing.T) map[string]string {
	t.Helper()
	ts := newTestServer(t)
	hold := newHoldRig(t)
	stranger := oidctest.New(t)
	strangerKey := stranger.PublishKey(t, "stranger-key")
	tokenOf := func(account, podUID, audience string) string {
		claims := stranger.Claims(account, audience)
		now := time.Now()
		claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
		if podUID != "" {
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
		}
		return stranger.Mint(t, strangerKey, claims)
	}
	answerOf := func(status int, body []byte) string {
		var refusal struct{ Code, Error string }
		_ = json.Unmarshal(body, &refusal)
		if refusal.Code != "" {
			return fmt.Sprintf("%d %s", status, refusal.Code)
		}
		return fmt.Sprintf("%d %s", status, refusal.Error)
	}
	bearer := func(base, method, path, token string) string {
		got := send(t, http.DefaultClient, request(t, method, base+path, nil, map[string]string{"Authorization": "Bearer " + token}))
		return answerOf(got.status, got.body)
	}
	answers := map[string]string{}
	for _, route := range api.KeySetRoutes() {
		path := concretePath(route.Pattern)
		switch route.Class {
		case api.KeySetOperator:
			answers[route.Method+" "+route.Pattern] = bearer(hold.url, route.Method, path, tokenOf(holdOperatorAccount, "", holdNATSAudience))
		case api.KeySetService:
			answers[route.Method+" "+route.Pattern] = bearer(ts.URL, route.Method, path, tokenOf(daemonAccount, "", podAudience))
		default:
			answers[route.Method+" "+route.Pattern] = bearer(ts.URL, route.Method, path, tokenOf(dispatchAccount, "", podAudience))
		}
	}

	answers["POST /v1/launcher-credentials/token"] = answerOf(ts.tokenLogin(t, tokenOf(daemonAccount, "", podAudience), ts.daemonRequest(t, newSigningKey(t))))
	credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
	podUID, podKey := uuid.NewString(), newSigningKey(t)
	status, body := ts.launcher(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, podKey), "pod_token": ts.podToken(t, workerAccount, podUID),
	})
	if status != http.StatusCreated {
		t.Fatalf("enrol the pod whose renewal is asked = %d %s, want 201", status, body)
	}
	enrollmentID := decode[wireEnrolled](t, body).EnrollmentID
	strangerPod := uuid.NewString()
	answers["POST /v1/enrollments"] = answerOf(ts.launcher(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": strangerPod, "thumbprint": thumbprintOf(t, newSigningKey(t)), "pod_token": tokenOf(workerAccount, strangerPod, podAudience),
	}))
	answers["POST /v1/enrollments/{id}/renew"] = answerOf(ts.session(t, podKey, enrollmentID, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew",
		map[string]any{"pod_token": tokenOf(workerAccount, podUID, podAudience)}))
	answers["POST /v1/oauth/exchange/pod-sessions (pod token)"] = answerOf(ts.registerPodSession(t, ts.accountToken(t, daemonAccount, "", time.Hour),
		tokenOf(ciphertest.ExchangeRolesAccount, uuid.NewString(), podAudience), "example-session"))
	form := url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {tokenOf(ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience)}, oauth.FormSubjectTokenType: {oauthwire.SubjectTokenTypeKubernetes},
		oauthwire.FormSession: {ciphertest.ExchangeSession},
	}
	exchanged := send(t, &http.Client{Transport: cipherclient.NewDPoPTransport(newSigningKey(t), http.DefaultTransport)},
		request(t, http.MethodPost, ts.URL+"/v1/oauth/token", strings.NewReader(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"}))
	answers["POST /v1/oauth/token"] = answerOf(exchanged.status, exchanged.body)
	return answers
}

// TestEachRouteAnswersAOneIssuerTokenOfAnotherIssuer: on a broker of one bare issuer, a token of
// another issuer is answered on every route that checks a token (otherIssuerAnswers) with the
// expected status and code: a listed caller's, a service's and an edge listener's bearer 401
// ACCOUNT_TOKEN_INVALID, the operator's 403 not_operator, the token login 401 TOKEN_INVALID, a
// pod's enrolment and renewal 403 POD_IDENTITY_MISMATCH, a registration's pod token 401
// POD_TOKEN_INVALID and the token exchange 400 invalid_request. A route added to the table later
// is a row this test has no answer for, and fails it until one is written.
func TestEachRouteAnswersAOneIssuerTokenOfAnotherIssuer(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"DELETE /v1/nats-hold/records":                          "403 not_operator",
		"GET /v1/grant-log":                                     "401 ACCOUNT_TOKEN_INVALID",
		"GET /v1/grants":                                        "401 ACCOUNT_TOKEN_INVALID",
		"GET /v1/launcher-credentials":                          "401 ACCOUNT_TOKEN_INVALID",
		"GET /v1/nats-hold":                                     "403 not_operator",
		"GET /v1/nats-hold/cutover":                             "403 not_operator",
		"GET /v1/nats-hold/records":                             "403 not_operator",
		"GET /v1/pending":                                       "401 ACCOUNT_TOKEN_INVALID",
		"GET /v1/person-signins":                                "401 ACCOUNT_TOKEN_INVALID",
		"GET /v1/project-repositories":                          "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/credential-requests/{record}/approve":         "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/credential-requests/{record}/deny":            "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/credential-requests/{record}/dismiss":         "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/github/app-operations":                        "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/enrollments":                                  "403 POD_IDENTITY_MISMATCH",
		"POST /v1/enrollments/{id}/renew":                       "403 POD_IDENTITY_MISMATCH",
		"POST /v1/grants/{id}/revoke-by-approver":               "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/launcher-credentials/token":                   "401 TOKEN_INVALID",
		"POST /v1/launcher-credentials/{id}/revoke-by-approver": "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/machine-logins/lookup":                        "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/nats-hold/restore":                            "403 not_operator",
		"POST /v1/oauth/exchange/actor-bindings":                "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/exchange/actor-bindings/end":            "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/exchange/pod-sessions (pod token)":      "401 POD_TOKEN_INVALID",
		"POST /v1/oauth/exchange/pod-sessions":                  "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/exchange/pod-sessions/release":          "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/introspect":                             "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/introspect/batch":                       "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/revoke":                                 "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/oauth/token":                                  "400 invalid_request",
		"POST /v1/person-signins/{id}/revoke":                   "401 ACCOUNT_TOKEN_INVALID",
		"POST /v1/person-subjects/revoke":                       "401 ACCOUNT_TOKEN_INVALID",
		"PUT /v1/nats-hold":                                     "403 not_operator",
		"PUT /v1/nats-hold/cutover":                             "403 not_operator",
		"PUT /v1/nats-hold/records":                             "403 not_operator",
	}
	got := otherIssuerAnswers(t)
	var mismatched []string
	for route, answer := range got {
		if want[route] != answer {
			mismatched = append(mismatched, fmt.Sprintf("%q: %q, // want %q", route, answer, want[route]))
		}
	}
	for route := range want {
		if _, asked := got[route]; !asked {
			mismatched = append(mismatched, fmt.Sprintf("%q is no route this broker serves, want %q", route, want[route]))
		}
	}
	sort.Strings(mismatched)
	if len(mismatched) > 0 {
		t.Fatalf("a token of another issuer is answered otherwise than expected:\n%s", strings.Join(mismatched, "\n"))
	}
}
