package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	listenerGoogleAudience   = "https://listener.example"
	listenerGoogleAccount    = "example-sink@example-project.iam.gserviceaccount.com"
	listenerGoogleOtherEmail = "example-other@example-project.iam.gserviceaccount.com"

	listenerListedSubject   = "system:serviceaccount:dispatch:envoy-broker"
	listenerUnlistedSubject = "system:serviceaccount:legion:legion-worker"
)

type googleStandIn struct {
	issuer     *oidctest.Issuer
	key        *oidctest.Key
	identities *googleIdentities
}

func newGoogleStandIn(t *testing.T, accounts ...string) googleStandIn {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-signing-key")
	verifier := oidc.NewLazyVerifier(issuer.URL(), listenerGoogleAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
	return googleStandIn{issuer: issuer, key: key, identities: &googleIdentities{audience: listenerGoogleAudience, verifier: verifier, accounts: accounts}}
}

func (g googleStandIn) token(t *testing.T, account string, verified any, audience string) string {
	t.Helper()
	claims := g.issuer.Claims("118000000000000000001", audience)
	if account != "" {
		claims["email"] = account
		claims["email_verified"] = verified
	}
	return g.issuer.Mint(t, g.key, claims)
}

type clusterIssuer struct {
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	verifier *oidc.LazyVerifier
}

func newClusterIssuer(t *testing.T) clusterIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-test-key")
	return clusterIssuer{issuer: issuer, key: key, verifier: oidc.NewLazyVerifier(issuer.URL(), listenerTestAudience, oidc.WithWaitArm(testwait.BoundArm(t)))}
}

func (c clusterIssuer) token(t *testing.T, subject string) string {
	t.Helper()
	return c.issuer.Mint(t, c.key, c.issuer.Claims(subject, listenerTestAudience))
}

func bearerRequest(path, authorize string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = "127.0.0.1:9020"
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	return request
}

var served = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

const googleRejectedMessage = "listener: Google identity token rejected"

func TestOIDCAccountsLimitTheProjectedTokenBranch(t *testing.T) {
	t.Parallel()
	cluster := newClusterIssuer(t)
	listedToken := cluster.token(t, listenerListedSubject)
	unlistedToken := cluster.token(t, listenerUnlistedSubject)

	cases := []struct {
		name                    string
		accounts                []string
		token                   string
		wantStatus              int
		wantReason, wantAccount string
	}{
		{name: "a listed subject is admitted", accounts: []string{listenerListedSubject}, token: listedToken, wantStatus: http.StatusNoContent},
		{name: "an unlisted subject is refused", accounts: []string{listenerListedSubject}, token: unlistedToken, wantStatus: http.StatusUnauthorized, wantReason: "not_listed", wantAccount: listenerUnlistedSubject},
		{name: "the list unset admits the listed subject as today", token: listedToken, wantStatus: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			recorder := httptest.NewRecorder()
			authorize := "Bearer " + tc.token
			apiAuth(listenerAPIAuth{verifier: cluster.verifier, accounts: tc.accounts, logger: logging.NewWithWriter("test-machine", &logged)}, served).
				ServeHTTP(recorder, bearerRequest("/v1/sessions", authorize))

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if tc.wantStatus == http.StatusUnauthorized && recorder.Body.String() != "{\"error\":\"unauthorized\"}\n" {
				t.Fatalf("body = %q, want the one unauthorized body every refused credential gets", recorder.Body.String())
			}
			assertRejectionLines(t, logged.String(), "listener: service-account token rejected", tc.wantReason, tc.wantAccount, tc.token)
		})
	}
}

func TestAListedGoogleIdentityIsAdmitted(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, listenerGoogleAccount)
	cluster := newClusterIssuer(t)
	googleToken := google.token(t, listenerGoogleAccount, true, listenerGoogleAudience)
	quotedTrue := google.token(t, listenerGoogleAccount, "true", listenerGoogleAudience)

	cases := []struct {
		name       string
		auth       listenerAPIAuth
		authorize  string
		wantStatus int
	}{
		{name: "a listener taking only Google identities admits a listed one", auth: listenerAPIAuth{google: google.identities}, authorize: "Bearer " + googleToken, wantStatus: http.StatusNoContent},
		{name: "email_verified written as the string true is verified, as Google documents", auth: listenerAPIAuth{google: google.identities}, authorize: "Bearer " + quotedTrue, wantStatus: http.StatusNoContent},
		{name: "a listed Google address is compared without case", auth: listenerAPIAuth{google: google.identities}, authorize: "Bearer " + google.token(t, strings.ToUpper(listenerGoogleAccount), true, listenerGoogleAudience), wantStatus: http.StatusNoContent},
		{name: "beside a projected-token verifier the Google token reaches the Google branch", auth: listenerAPIAuth{verifier: cluster.verifier, accounts: []string{listenerListedSubject}, google: google.identities}, authorize: "Bearer " + googleToken, wantStatus: http.StatusNoContent},
		{name: "beside Google identities a listed projected token still reaches its own branch", auth: listenerAPIAuth{verifier: cluster.verifier, accounts: []string{listenerListedSubject}, google: google.identities}, authorize: "Bearer " + cluster.token(t, listenerListedSubject), wantStatus: http.StatusNoContent},
		{name: "a listener taking only Google identities is not open", auth: listenerAPIAuth{google: google.identities}, wantStatus: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			auth := tc.auth
			auth.logger = logging.NewWithWriter("test-machine", &logged)
			recorder := httptest.NewRecorder()
			apiAuth(auth, served).ServeHTTP(recorder, bearerRequest("/v1/sessions", tc.authorize))

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s; log: %s", recorder.Code, tc.wantStatus, recorder.Body.String(), logged.String())
			}
			assertRejectionLines(t, logged.String(), googleRejectedMessage, "", "", "")
			assertRejectionLog(t, logged.String(), "", tc.authorize)
		})
	}
}

func TestGoogleIssuerAliasesReachTheGoogleBranch(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-signing-key")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	google := &googleIdentities{
		audience: listenerGoogleAudience,
		verifier: oidc.DiscoveredVerifier(oidc.NewWithKeys(oidc.GoogleIssuer, listenerGoogleAudience, keys), oidc.WithWaitArm(testwait.BoundArm(t))),
		accounts: []string{listenerGoogleAccount},
	}
	cluster := newClusterIssuer(t)
	for _, iss := range []string{"https://accounts.google.com", "accounts.google.com"} {
		for _, both := range []bool{false, true} {
			for _, listed := range []bool{true, false} {
				t.Run(fmt.Sprintf("issuer=%s/projected=%t/listed=%t", iss, both, listed), func(t *testing.T) {
					account := listenerGoogleAccount
					wantStatus, wantReason := http.StatusNoContent, ""
					if !listed {
						account = listenerGoogleOtherEmail
						wantStatus, wantReason = http.StatusUnauthorized, "not_listed"
					}
					claims := issuer.Claims("118000000000000000001", listenerGoogleAudience)
					claims["iss"], claims["email"], claims["email_verified"] = iss, account, true
					raw := issuer.Mint(t, key, claims)
					var logged logtest.Buffer
					auth := listenerAPIAuth{google: google, logger: logging.NewWithWriter("test-machine", &logged)}
					if both {
						auth.verifier = cluster.verifier
					}
					recorder := httptest.NewRecorder()
					apiAuth(auth, served).ServeHTTP(recorder, bearerRequest("/v1/sessions", "Bearer "+raw))
					if recorder.Code != wantStatus {
						t.Fatalf("status = %d, want %d; body = %s; log: %s", recorder.Code, wantStatus, recorder.Body.String(), logged.String())
					}
					assertRejectionLines(t, logged.String(), googleRejectedMessage, wantReason, account, raw)
					assertRejectionLog(t, logged.String(), "", raw)
				})
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnlistedGoogleIdentityIsRefused(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, listenerGoogleAccount)
	cluster := newClusterIssuer(t)

	cases := []struct {
		name        string
		token       string
		wantReason  string
		wantAccount string
	}{
		{name: "an account the list does not name", token: google.token(t, listenerGoogleOtherEmail, true, listenerGoogleAudience), wantReason: "not_listed", wantAccount: listenerGoogleOtherEmail},
		{name: "a listed account whose address Google has not verified", token: google.token(t, listenerGoogleAccount, false, listenerGoogleAudience), wantReason: "email_not_verified", wantAccount: listenerGoogleAccount},
		{name: "an address that only Unicode case folding makes the listed one", token: google.token(t, strings.Replace(listenerGoogleAccount, "k", "\u212a", 1), true, listenerGoogleAudience), wantReason: "not_listed", wantAccount: strings.Replace(listenerGoogleAccount, "k", "\u212a", 1)},
		{name: "a token minted without format=full, which names no account", token: google.token(t, "", nil, listenerGoogleAudience), wantReason: "no_email"},
		{name: "a listed account's token for another audience", token: google.token(t, listenerGoogleAccount, true, "https://other.example"), wantReason: "audience"},
		{name: "a projected token on a listener that takes only Google identities", token: cluster.token(t, listenerListedSubject), wantReason: "issuer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			recorder := httptest.NewRecorder()
			apiAuth(listenerAPIAuth{google: google.identities, logger: logging.NewWithWriter("test-machine", &logged)}, served).
				ServeHTTP(recorder, bearerRequest("/v1/sessions", "Bearer "+tc.token))

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body = %s", recorder.Code, recorder.Body.String())
			}
			if body := recorder.Body.String(); body != "{\"error\":\"unauthorized\"}\n" {
				t.Fatalf("body = %q, want the one unauthorized body every refused credential gets", body)
			}
			assertRejectionLines(t, logged.String(), googleRejectedMessage, tc.wantReason, tc.wantAccount, tc.token)
		})
	}
}

func requestSeries(t *testing.T, met *metrics.Registry) map[[2]string]int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return parseRequestSeries(t, recorder.Body.String())
}

func parseRequestSeries(t *testing.T, exposition string) map[[2]string]int64 {
	t.Helper()
	series := map[[2]string]int64{}
	scanner := bufio.NewScanner(strings.NewReader(exposition))
	for scanner.Scan() {
		labels, ok := strings.CutPrefix(scanner.Text(), "envoy_listener_requests_total{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(labels, "} ")
		if !ok {
			t.Fatalf("a sample with no value: %q", scanner.Text())
		}
		var credential, path string
		if _, err := fmt.Sscanf(strings.ReplaceAll(labels, ",", " "), "credential=%q path=%q", &credential, &path); err != nil {
			t.Fatalf("a sample whose labels are not credential and path: %q (%v)", scanner.Text(), err)
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("a sample whose value is not a count: %q", scanner.Text())
		}
		series[[2]string{credential, path}] = count
	}
	return series
}

func TestEveryAdmittedRequestCountsItsCredential(t *testing.T) {
	t.Parallel()
	const shared = "expected-token"
	cluster := newClusterIssuer(t)
	google := newGoogleStandIn(t, listenerGoogleAccount)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says("access-token-counted", sessionAnswer("ses_counted", "ada@example.com", caller.JKT()))

	met := metrics.New()
	requests := newListenerRequests(met)
	logger := logging.NewWithWriter("test-machine", io.Discard)
	gate := newStartingGate("v1", logger)
	routes := http.NewServeMux()
	for _, pattern := range []string{"/v1/sessions", "/v1/registry/", "/v1/messages/publish"} {
		routes.Handle(pattern, served)
	}
	gate.open(routes)
	closed := apiAuth(listenerAPIAuth{
		token:    shared,
		verifier: cluster.verifier,
		google:   google.identities,
		brokers:  listenerBrokerTokens(t, broker),
		logger:   logger,
		requests: requests,
		route:    gate.route,
	}, gate)
	open := apiAuth(listenerAPIAuth{logger: logger, requests: requests, route: gate.route}, gate)
	openWithBrokers := apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, broker), logger: logger, requests: requests, route: gate.route}, gate)

	rows := []struct {
		credential string
		path       string
		handler    http.Handler
		request    func() *http.Request
	}{
		{"shared_token", "/v1/sessions", closed, func() *http.Request { return bearerRequest("/v1/sessions", "Bearer "+shared) }},
		{"oidc", "/v1/registry/", closed, func() *http.Request {
			return bearerRequest("/v1/registry/ses_oidc", "Bearer "+cluster.token(t, listenerUnlistedSubject))
		}},
		{"google", "/v1/sessions", closed, func() *http.Request {
			return bearerRequest("/v1/sessions", "Bearer "+google.token(t, listenerGoogleAccount, true, listenerGoogleAudience))
		}},
		{"broker", "/v1/messages/publish", closed, func() *http.Request {
			return brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", "access-token-counted", `{}`)
		}},
		{"none", "/v1/registry/", open, func() *http.Request { return bearerRequest("/v1/registry/ses_anyone", "") }},
		{"none_broker_token", "/v1/messages/publish", open, func() *http.Request {
			return brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", "access-token-counted", `{}`)
		}},
		{"broker", "/v1/sessions", openWithBrokers, func() *http.Request {
			return brokerTokenRequest(t, caller, http.MethodGet, "/v1/sessions", "access-token-counted", "")
		}},
	}
	for _, row := range rows {
		before := requestSeries(t, met)
		if count := before[[2]string{row.credential, row.path}]; count != 0 {
			t.Fatalf("credential %s on %s reads %d before any request of it", row.credential, row.path, count)
		}
		recorder := httptest.NewRecorder()
		row.handler.ServeHTTP(recorder, row.request())
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("credential %s: status = %d, want 204; body = %s", row.credential, recorder.Code, recorder.Body.String())
		}
		after := requestSeries(t, met)
		if count := after[[2]string{row.credential, row.path}]; count != 1 {
			t.Fatalf("credential %s on %s reads %d after one admitted request, want 1; series: %v", row.credential, row.path, count, after)
		}
		for key, count := range after {
			if key != [2]string{row.credential, row.path} && count != before[key] {
				t.Fatalf("a request admitted on %s moved the series %v from %d to %d", row.credential, key, before[key], count)
			}
		}
	}

	misdirected := bearerRequest("/v1/sessions", "")
	misdirected.Host = "rebind.attacker.example"
	for _, refused := range []struct {
		name    string
		handler http.Handler
		request *http.Request
	}{
		{"a wrong bearer", closed, bearerRequest("/v1/sessions", "Bearer wrong-token")},
		{"an unlisted Google identity", closed, bearerRequest("/v1/sessions", "Bearer "+google.token(t, listenerGoogleOtherEmail, true, listenerGoogleAudience))},
		{"an unverified Google identity", closed, bearerRequest("/v1/sessions", "Bearer "+google.token(t, listenerGoogleAccount, false, listenerGoogleAudience))},
		{"a broker token the broker does not know", closed, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", "access-token-unknown", `{}`)},
		{"a Host the open listener does not serve", open, misdirected},
		{"the exempt /metrics on the open listener", open, bearerRequest("/metrics", "")},
	} {
		before := requestSeries(t, met)
		refused.handler.ServeHTTP(httptest.NewRecorder(), refused.request)
		if after := requestSeries(t, met); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Fatalf("%s moved the series: %v, then %v", refused.name, before, after)
		}
	}
}

func TestTheSharedTokenAndTheOpenPathWarnOnceAMinute(t *testing.T) {
	t.Parallel()
	const shared = "expected-token"
	cluster := newClusterIssuer(t)
	fake := clocktest.New(time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC))
	var logged logtest.Buffer
	logger := logging.NewWithWriter("test-machine", &logged)
	gate := newStartingGate("v1", logger)
	routes := http.NewServeMux()
	routes.Handle("/v1/sessions", served)
	gate.open(routes)
	closed := apiAuth(listenerAPIAuth{token: shared, verifier: cluster.verifier, logger: logger, route: gate.route, clock: fake}, gate)
	open := apiAuth(listenerAPIAuth{logger: logger, route: gate.route, clock: fake}, gate)
	caller := ciphertokentest.NewCaller(t)
	unverified := func() *http.Request {
		return brokerTokenRequest(t, caller, http.MethodGet, "/v1/sessions", "access-token-unverified", "")
	}
	warned := map[string]string{
		sharedTokenAdmittedMessage:      credentialSharedToken,
		openAdmittedMessage:             credentialNone,
		unverifiedBrokerAdmittedMessage: credentialNoneBrokerToken,
	}

	lines := func(message string) []string {
		var found []string
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			if strings.Contains(line, message) {
				found = append(found, line)
			}
		}
		return found
	}
	serve := func(handler http.Handler, request *http.Request) {
		t.Helper()
		request.RemoteAddr = "192.0.2.7:41000"
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
	}

	for range 3 {
		serve(closed, bearerRequest("/v1/sessions", "Bearer "+shared))
		serve(open, bearerRequest("/v1/sessions", ""))
		serve(open, unverified())
		serve(closed, bearerRequest("/v1/sessions", "Bearer "+cluster.token(t, listenerListedSubject)))
	}
	for message, credential := range warned {
		found := lines(message)
		if len(found) != 1 {
			t.Fatalf("%d lines %q within the minute, want 1; log: %s", len(found), message, logged.String())
		}
		for _, want := range []string{`"level":"WARN"`, `"credential":"` + credential + `"`, `"path":"/v1/sessions"`, `"remote":"192.0.2.7:41000"`, `"held":0`} {
			if !strings.Contains(found[0], want) {
				t.Fatalf("the first line %q does not carry %s", found[0], want)
			}
		}
	}
	if strings.Contains(logged.String(), `"credential":"oidc"`) {
		t.Fatalf("an admission on a projected token logged a warning: %s", logged.String())
	}

	fake.Advance(time.Minute - time.Second)
	serve(closed, bearerRequest("/v1/sessions", "Bearer "+shared))
	serve(open, bearerRequest("/v1/sessions", ""))
	serve(open, unverified())
	for message := range warned {
		if found := lines(message); len(found) != 1 {
			t.Fatalf("%d lines %q a second before the minute ends, want 1; log: %s", len(found), message, logged.String())
		}
	}
	fake.Advance(time.Second)
	serve(closed, bearerRequest("/v1/sessions", "Bearer "+shared))
	serve(open, bearerRequest("/v1/sessions", ""))
	serve(open, unverified())
	for message := range warned {
		found := lines(message)
		if len(found) != 2 {
			t.Fatalf("%d lines %q once a minute had passed, want 2; log: %s", len(found), message, logged.String())
		}
		if !strings.Contains(found[1], `"held":3`) {
			t.Fatalf("the second line %q does not say it held back the three admissions since the first", found[1])
		}
	}
}

func TestResolveListenerOIDCAccounts(t *testing.T) {
	t.Parallel()
	const issuer = "https://oidc.eks.example/id/CLUSTER"
	cases := []struct {
		name      string
		value     string
		issuer    string
		want      []string
		wantError string
	}{
		{name: "unset admits every subject the verifier verifies", issuer: issuer},
		{name: "unset with no verifier", issuer: ""},
		{name: "a value of only spaces", value: "   ", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only white space", value: " \n\t ", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only commas", value: ", ,,", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only a no-break space", value: "\u00a0", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only spaces with no verifier", value: "  ", wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "whitespace-separated subjects", value: " " + listenerListedSubject + "\n\t" + listenerUnlistedSubject + " ", issuer: issuer, want: []string{listenerListedSubject, listenerUnlistedSubject}},
		{name: "comma-separated subjects", value: listenerListedSubject + "," + listenerUnlistedSubject, issuer: issuer, want: []string{listenerListedSubject, listenerUnlistedSubject}},
		{name: "subjects separated by a comma and a space", value: listenerListedSubject + ", " + listenerUnlistedSubject, issuer: issuer, want: []string{listenerListedSubject, listenerUnlistedSubject}},
		{name: "a trailing comma leaves an empty entry", value: listenerListedSubject + ",", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS holds an empty entry"},
		{name: "two commas leave an empty entry", value: listenerListedSubject + ", ," + listenerUnlistedSubject, issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS holds an empty entry"},
		{name: "a leading comma leaves an empty entry", value: "," + listenerListedSubject, issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS holds an empty entry"},
		{name: "a list with no verifier to hold to it", value: listenerListedSubject, wantError: "ENVOY_OIDC_ACCOUNTS needs ENVOY_OIDC_ISSUER"},
		{name: "an entry that is not a ServiceAccount subject", value: listenerListedSubject + " dispatch:envoy-broker", issuer: issuer, wantError: `"dispatch:envoy-broker"`},
		{name: "a subject with no name", value: "system:serviceaccount:dispatch:", issuer: issuer, wantError: `"system:serviceaccount:dispatch:"`},
		{name: "a subject with a third part", value: "system:serviceaccount:dispatch:envoy:broker", issuer: issuer, wantError: `"system:serviceaccount:dispatch:envoy:broker"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveListenerOIDCAccounts(func(key string) string {
				if key == "ENVOY_OIDC_ACCOUNTS" {
					return tc.value
				}
				return ""
			}, tc.issuer)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want one carrying %s", err, tc.wantError)
				}
				return
			}
			if err != nil || fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("resolveListenerOIDCAccounts(%q) = %q, %v; want %q", tc.value, got, err, tc.want)
			}
		})
	}
}

func TestResolveListenerGoogleConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		env          map[string]string
		wantAudience string
		wantAccounts []string
		wantError    string
	}{
		{name: "neither set takes no Google identity", env: map[string]string{}},
		{
			name:         "both set, each account compared in lower case",
			env:          map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": " " + listenerGoogleAudience + " ", "ENVOY_OIDC_GOOGLE_ACCOUNTS": "Example-Sink@Example-Project.iam.gserviceaccount.com\n" + listenerGoogleOtherEmail},
			wantAudience: listenerGoogleAudience,
			wantAccounts: []string{listenerGoogleAccount, listenerGoogleOtherEmail},
		},
		{name: "an audience no account is listed for", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": listenerGoogleAudience}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS is required when ENVOY_OIDC_GOOGLE_AUDIENCE is set"},
		{name: "accounts with no audience", env: map[string]string{"ENVOY_OIDC_GOOGLE_ACCOUNTS": listenerGoogleAccount}, wantError: "ENVOY_OIDC_GOOGLE_AUDIENCE is required when ENVOY_OIDC_GOOGLE_ACCOUNTS is set"},
		{name: "an entry that is not an address", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": "example-sink"}, wantError: `"example-sink"`},
		{
			name:         "accounts separated by a comma and a space",
			env:          map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": listenerGoogleAccount + ", " + listenerGoogleOtherEmail},
			wantAudience: listenerGoogleAudience,
			wantAccounts: []string{listenerGoogleAccount, listenerGoogleOtherEmail},
		},
		{name: "a trailing comma leaves an empty entry", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": listenerGoogleAccount + ","}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS holds an empty entry"},
		{name: "only commas", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": ", ,"}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS holds an empty entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			audience, accounts, err := resolveListenerGoogleConfig(func(key string) string { return tc.env[key] })
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want one carrying %s", err, tc.wantError)
				}
				return
			}
			if err != nil || audience != tc.wantAudience || fmt.Sprint(accounts) != fmt.Sprint(tc.wantAccounts) {
				t.Fatalf("resolveListenerGoogleConfig(%v) = %q, %q, %v; want %q, %q", tc.env, audience, accounts, err, tc.wantAudience, tc.wantAccounts)
			}
		})
	}
}

func TestGoogleIssuerOnAProjectedOnlyListener(t *testing.T) {
	t.Parallel()
	cluster := newClusterIssuer(t)
	keys, err := oidc.NewKeys(testwait.Context(t), cluster.issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	claims := cluster.issuer.Claims("118000000000000000001", listenerTestAudience)
	claims["iss"] = "https://accounts.google.com"
	raw := cluster.issuer.Mint(t, cluster.key, claims)
	for _, tc := range []struct {
		name       string
		verifier   *oidc.LazyVerifier
		wantStatus int
		wantReason string
	}{
		{name: "the cluster verifier refuses Google's issuer", verifier: cluster.verifier, wantStatus: http.StatusUnauthorized, wantReason: "issuer"},
		{name: "a verifier configured for Google still admits it without a Google account list", verifier: oidc.DiscoveredVerifier(oidc.NewWithKeys(oidc.GoogleIssuer, listenerTestAudience, keys), oidc.WithWaitArm(testwait.BoundArm(t))), wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			recorder := httptest.NewRecorder()
			apiAuth(listenerAPIAuth{verifier: tc.verifier, logger: logging.NewWithWriter("test-machine", &logged)}, served).
				ServeHTTP(recorder, bearerRequest("/v1/sessions", "Bearer "+raw))
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; log: %s", recorder.Code, tc.wantStatus, logged.String())
			}
			assertRejectionLog(t, logged.String(), tc.wantReason, "Bearer "+raw)
			assertRejectionLines(t, logged.String(), googleRejectedMessage, "", "", raw)
		})
	}
}

func TestAdmissionWarningsCountConcurrentAdmissions(t *testing.T) {
	t.Parallel()
	clock := time.Unix(0, 0)
	warnings := newAdmissionWarnings(func() time.Time { return clock })
	var logged markedLog
	logger := logging.NewWithWriter("test-machine", &logged)
	request := bearerRequest("/v1/sessions", "")
	var workers sync.WaitGroup
	for range 64 {
		for _, credential := range []string{credentialSharedToken, credentialNone} {
			workers.Add(1)
			go func() {
				defer workers.Done()
				warnings.admitted(logger, credential, "/v1/sessions", request)
			}()
		}
	}
	workers.Wait()
	clock = clock.Add(time.Minute)
	for _, credential := range []string{credentialSharedToken, credentialNone} {
		warnings.admitted(logger, credential, "/v1/sessions", request)
	}
	decoder := json.NewDecoder(&logged)
	held := map[string][]int{}
	for decoder.More() {
		var line struct {
			Credential string `json:"credential"`
			Held       int    `json:"held"`
		}
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("warning is not JSON: %v", err)
		}
		held[line.Credential] = append(held[line.Credential], line.Held)
	}
	if len(held) != 2 {
		t.Fatalf("warning credentials = %v, want shared_token and none", held)
	}
	for _, credential := range []string{credentialSharedToken, credentialNone} {
		if got := held[credential]; len(got) != 2 || got[0] != 0 || got[1] != 63 {
			t.Fatalf("%s held counts = %v, want [0 63]", credential, got)
		}
	}
}

func TestAPIAuthRefusesAnAuthItCannotServe(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	for _, tc := range []struct {
		name string
		auth listenerAPIAuth
	}{
		{name: "an open listener with no logger", auth: listenerAPIAuth{}},
		{name: "Google identities with no verifier", auth: listenerAPIAuth{google: &googleIdentities{audience: listenerGoogleAudience, accounts: []string{listenerGoogleAccount}}, logger: logger}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("apiAuth built a handler from an auth it cannot serve")
				}
			}()
			apiAuth(tc.auth, served)
		})
	}
}

func TestTheRouteLabelIsAPatternNeverAPath(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	gate := newStartingGate("v1", logger)
	handler := v1API(listenerAPIAuth{logger: logger, requests: newListenerRequests(met), route: gate.route}, gate, newOldPrograms(met, logger))
	outer := http.NewServeMux()
	outer.Handle("/v1", handler)
	outer.Handle("/v1/", handler)
	call := func(path string) {
		t.Helper()
		outer.ServeHTTP(httptest.NewRecorder(), bearerRequest(path, ""))
	}

	call("/v1/registry/ses_before_the_gate_opens")
	routes := http.NewServeMux()
	routes.Handle("/v1/registry/", served)
	routes.Handle("GET /v1/github/checks/wait", served)
	gate.open(routes)
	call("/v1/github/checks/wait?repo=example%2Frepo&pr=42")
	call("/v1/registry/ses_one")
	call("/v1/registry/ses_two")
	call("/v1/no-route/of/any/kind")

	want := map[[2]string]int64{
		{credentialNone, "/v1/"}:                       1,
		{credentialNone, "/v1/registry/"}:              2,
		{credentialNone, "GET /v1/github/checks/wait"}: 1,
	}
	if got := requestSeries(t, met); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("series = %v, want %v", got, want)
	}
}

func TestTheRouteLabelStaysBoundedForUnusualRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path, host, token string
		closed                          bool
		wantStatus                      int
		wantPath                        string
	}{
		{name: "a session path", method: http.MethodGet, path: "/v1/registry/ses_one", host: "localhost", wantStatus: http.StatusNoContent, wantPath: "/v1/registry/"},
		{name: "a repeated slash redirects before admission", method: http.MethodGet, path: "/v1//registry/ses_one", host: "localhost", wantStatus: http.StatusTemporaryRedirect},
		{name: "a dot segment redirects before admission", method: http.MethodGet, path: "/v1/registry/../unknown", host: "localhost", wantStatus: http.StatusTemporaryRedirect},
		{name: "an escaped slash stays in its route", method: http.MethodGet, path: "/v1/registry/ses%2fone", host: "localhost", wantStatus: http.StatusNoContent, wantPath: "/v1/registry/"},
		{name: "an inner slash redirect", method: http.MethodGet, path: "/v1/registry", host: "localhost", wantStatus: http.StatusTemporaryRedirect, wantPath: "/v1/registry/"},
		{name: "CONNECT with an inner slash redirect", method: http.MethodConnect, path: "/v1/registry", host: "localhost", wantStatus: http.StatusTemporaryRedirect, wantPath: "/v1/registry/"},
		{name: "CONNECT leaves a repeated slash alone", method: http.MethodConnect, path: "/v1//registry/ses_one", host: "localhost", wantStatus: http.StatusNotFound, wantPath: "/v1/"},
		{name: "CONNECT leaves a dot segment alone", method: http.MethodConnect, path: "/v1/registry/../ses_one", host: "localhost", wantStatus: http.StatusNoContent, wantPath: "/v1/registry/"},
		{name: "an empty Host is refused when open", method: http.MethodGet, path: "/v1/registry/ses_one", wantStatus: http.StatusMisdirectedRequest},
		{name: "an empty Host is unused beside a bearer", method: http.MethodGet, path: "/v1/registry/ses_one", token: "shared-example", wantStatus: http.StatusNoContent, wantPath: "/v1/registry/"},
		{name: "a closed gate refuses before admission", method: http.MethodGet, path: "/v1/registry/ses_one", host: "localhost", closed: true, wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			met := metrics.New()
			logger := logging.NewWithWriter("test-machine", io.Discard)
			gate := newStartingGate("v1", logger)
			if !tc.closed {
				routes := http.NewServeMux()
				routes.Handle("/v1/registry/", served)
				gate.open(routes)
			}
			handler := v1API(listenerAPIAuth{token: tc.token, logger: logger, requests: newListenerRequests(met), route: gate.route}, gate, newOldPrograms(met, logger))
			outer := http.NewServeMux()
			outer.Handle("/v1", handler)
			outer.Handle("/v1/", handler)
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			request.Method, request.Host = tc.method, tc.host
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			recorder := httptest.NewRecorder()
			outer.ServeHTTP(recorder, request)
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			series := requestSeries(t, met)
			if tc.wantPath == "" {
				if len(series) != 0 {
					t.Fatalf("a request refused before admission counted: %v", series)
				}
				return
			}
			credential := credentialNone
			if tc.token != "" {
				credential = credentialSharedToken
			}
			if len(series) != 1 || series[[2]string{credential, tc.wantPath}] != 1 {
				t.Fatalf("series = %v, want one request under %s and %s", series, credential, tc.wantPath)
			}
		})
	}
}

func TestASendThatFailsItsSignInLeavesItsLine(t *testing.T) {
	t.Parallel()
	var logged logtest.Buffer
	met, logger := metrics.New(), logging.NewWithWriter("test-machine", &logged)
	gate := newStartingGate("v1", logger)
	auth := listenerAPIAuth{token: listenerTestToken, logger: logger, requests: newListenerRequests(met), route: gate.route}
	handler := v1API(auth, gate, newOldPrograms(met, logger))
	send := func(wantStatus int, wantOutcome string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(recorder, request)
		if lines := logged.Lines(`"msg":"listener send"`); recorder.Code != wantStatus || !strings.Contains(lines, wantOutcome) {
			t.Fatalf("status %d, want %d, and the lines %s lack %q", recorder.Code, wantStatus, lines, wantOutcome)
		}
	}

	send(http.StatusServiceUnavailable, "auth_unavailable")
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/send", served)
	gate.open(routes)
	send(http.StatusUnauthorized, "auth_refused")
}
