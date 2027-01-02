package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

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
	cluster := callerstest.NewClusterIssuer(t)
	google := callerstest.NewGoogleIssuer(t)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says("access-token-counted", callerstest.SessionAnswer("ses_counted", "ada@example.com", caller.JKT()))

	met := metrics.New()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	gate := startup.NewGate("v1", logger)
	routes := http.NewServeMux()
	for _, pattern := range []string{"/v1/sessions", "/v1/registry/", "/v1/messages/publish"} {
		routes.Handle(pattern, callerstest.NoContent)
	}
	gate.Open(routes)
	counted := callers.Auth{Logger: logger, Route: gate.Route}
	counted.RegisterMetrics(met)
	withAll, withBrokers := counted, counted
	withAll.Token, withAll.Verifier, withAll.Brokers = shared, cluster.Verifier, listenerBrokerTokens(t, broker)
	withAll.Google = &callers.GoogleIdentities{Audience: callerstest.GoogleAudience, Verifier: google.Verifier, Accounts: []string{callerstest.GoogleAccount}}
	withBrokers.Brokers = listenerBrokerTokens(t, broker)
	closed, open, openWithBrokers := callers.Admit(withAll, gate), callers.Admit(counted, gate), callers.Admit(withBrokers, gate)

	rows := []struct {
		credential string
		path       string
		handler    http.Handler
		request    func() *http.Request
	}{
		{"shared_token", "/v1/sessions", closed, func() *http.Request { return callerstest.BearerRequest("/v1/sessions", "Bearer "+shared) }},
		{"oidc", "/v1/registry/", closed, func() *http.Request {
			return callerstest.BearerRequest("/v1/registry/ses_oidc", "Bearer "+cluster.Token(t, callerstest.UnlistedSubject))
		}},
		{"google", "/v1/sessions", closed, func() *http.Request {
			return callerstest.BearerRequest("/v1/sessions", "Bearer "+google.Token(t, callerstest.GoogleAccount, true, callerstest.GoogleAudience))
		}},
		{"broker", "/v1/messages/publish", closed, func() *http.Request {
			return callerstest.BrokerRequest(t, caller, http.MethodPost, "/v1/messages/publish", "access-token-counted", `{}`)
		}},
		{"none", "/v1/registry/", open, func() *http.Request { return callerstest.BearerRequest("/v1/registry/ses_anyone", "") }},
		{"none_broker_token", "/v1/messages/publish", open, func() *http.Request {
			return callerstest.BrokerRequest(t, caller, http.MethodPost, "/v1/messages/publish", "access-token-counted", `{}`)
		}},
		{"broker", "/v1/sessions", openWithBrokers, func() *http.Request {
			return callerstest.BrokerRequest(t, caller, http.MethodGet, "/v1/sessions", "access-token-counted", "")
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

	misdirected := callerstest.BearerRequest("/v1/sessions", "")
	misdirected.Host = "rebind.attacker.example"
	for _, refused := range []struct {
		name    string
		handler http.Handler
		request *http.Request
	}{
		{"a wrong bearer", closed, callerstest.BearerRequest("/v1/sessions", "Bearer wrong-token")},
		{"an unlisted Google identity", closed, callerstest.BearerRequest("/v1/sessions", "Bearer "+google.Token(t, callerstest.GoogleOtherAccount, true, callerstest.GoogleAudience))},
		{"an unverified Google identity", closed, callerstest.BearerRequest("/v1/sessions", "Bearer "+google.Token(t, callerstest.GoogleAccount, false, callerstest.GoogleAudience))},
		{"a broker token the broker does not know", closed, callerstest.BrokerRequest(t, caller, http.MethodPost, "/v1/messages/publish", "access-token-unknown", `{}`)},
		{"a Host the open listener does not serve", open, misdirected},
		{"the exempt /metrics on the open listener", open, callerstest.BearerRequest("/metrics", "")},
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
	cluster := callerstest.NewClusterIssuer(t)
	fake := clocktest.New(time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC))
	var logged logtest.Buffer
	logger := logging.NewWithWriter("test-machine", &logged)
	gate := startup.NewGate("v1", logger)
	routes := http.NewServeMux()
	routes.Handle("/v1/sessions", callerstest.NoContent)
	gate.Open(routes)
	closed := callers.Admit(callers.Auth{Token: shared, Verifier: cluster.Verifier, Logger: logger, Route: gate.Route, Clock: fake}, gate)
	open := callers.Admit(callers.Auth{Logger: logger, Route: gate.Route, Clock: fake}, gate)
	caller := ciphertokentest.NewCaller(t)
	unverified := func() *http.Request {
		return callerstest.BrokerRequest(t, caller, http.MethodGet, "/v1/sessions", "access-token-unverified", "")
	}
	warned := map[string]string{
		"listener: request admitted on the shared token":                               callers.CredentialSharedToken,
		admittedWithNoCredential:                                                       callers.CredentialNone,
		"listener: request admitted with a broker token this listener does not verify": callers.CredentialNoneBrokerToken,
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
		serve(closed, callerstest.BearerRequest("/v1/sessions", "Bearer "+shared))
		serve(open, callerstest.BearerRequest("/v1/sessions", ""))
		serve(open, unverified())
		serve(closed, callerstest.BearerRequest("/v1/sessions", "Bearer "+cluster.Token(t, callerstest.ListedSubject)))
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
	serve(closed, callerstest.BearerRequest("/v1/sessions", "Bearer "+shared))
	serve(open, callerstest.BearerRequest("/v1/sessions", ""))
	serve(open, unverified())
	for message := range warned {
		if found := lines(message); len(found) != 1 {
			t.Fatalf("%d lines %q a second before the minute ends, want 1; log: %s", len(found), message, logged.String())
		}
	}
	fake.Advance(time.Second)
	serve(closed, callerstest.BearerRequest("/v1/sessions", "Bearer "+shared))
	serve(open, callerstest.BearerRequest("/v1/sessions", ""))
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

func TestTheRouteLabelIsAPatternNeverAPath(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	gate := startup.NewGate("v1", logger)
	auth := callers.Auth{Logger: logger, Route: gate.Route}
	auth.RegisterMetrics(met)
	handler := v1API(auth, gate, newOldPrograms(met, logger))
	outer := http.NewServeMux()
	outer.Handle("/v1", handler)
	outer.Handle("/v1/", handler)
	call := func(path string) {
		t.Helper()
		outer.ServeHTTP(httptest.NewRecorder(), callerstest.BearerRequest(path, ""))
	}

	call("/v1/registry/ses_before_the_gate_opens")
	routes := http.NewServeMux()
	routes.Handle("/v1/registry/", callerstest.NoContent)
	routes.Handle("GET /v1/github/checks/wait", callerstest.NoContent)
	gate.Open(routes)
	call("/v1/github/checks/wait?repo=example%2Frepo&pr=42")
	call("/v1/registry/ses_one")
	call("/v1/registry/ses_two")
	call("/v1/no-route/of/any/kind")

	want := map[[2]string]int64{
		{callers.CredentialNone, "/v1/"}:                       1,
		{callers.CredentialNone, "/v1/registry/"}:              2,
		{callers.CredentialNone, "GET /v1/github/checks/wait"}: 1,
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
			gate := startup.NewGate("v1", logger)
			if !tc.closed {
				routes := http.NewServeMux()
				routes.Handle("/v1/registry/", callerstest.NoContent)
				gate.Open(routes)
			}
			auth := callers.Auth{Token: tc.token, Logger: logger, Route: gate.Route}
			auth.RegisterMetrics(met)
			handler := v1API(auth, gate, newOldPrograms(met, logger))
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
			credential := callers.CredentialNone
			if tc.token != "" {
				credential = callers.CredentialSharedToken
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
	gate := startup.NewGate("v1", logger)
	auth := callers.Auth{Token: listenerTestToken, Logger: logger, Route: gate.Route}
	auth.RegisterMetrics(met)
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

	send(http.StatusServiceUnavailable, "starting")
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/send", callerstest.NoContent)
	gate.Open(routes)
	send(http.StatusUnauthorized, "auth_refused")
}
