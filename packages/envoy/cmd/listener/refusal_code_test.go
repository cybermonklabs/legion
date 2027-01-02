package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// codeless finds the 503 body requireRefusalCode and checkRefusalCodes hold a route to: one that
// holds an error and names no code listenerwire exports, so an empty code, a blank one or one no
// client knows, and one that is no JSON object at all, as http.Error writes it. A body with a known
// code, or a JSON object with no error at all, is no codeless refusal.
func TestCodelessFindsARefusalThatNamesNoCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body     string
		codeless bool
	}{
		{`{"error":"service starting"}`, true},
		{`{"error":""}`, true},
		{`{"code":"","error":"envoy: the message bus did not answer: x"}`, true},
		{`{"error":"envoy: the agent list is refilling","reason":"refilling"}`, true},
		{`{"code":" ","error":"service starting"}`, true},
		{`{"code":"bogus_cause","error":"service starting"}`, true},
		{`{"code":"Service_Starting","error":"service starting"}`, true},
		{`{"code":123,"error":"service starting"}`, true},
		{`{"code":null,"error":"service starting"}`, true},
		{`{"error":null}`, true},
		{`{"code":"service_starting","error":"service starting"}`, false},
		{`{"code":"no_grant","error":"no grant","reason":"no_grant"}`, false},
		{`{"status":"starting"}`, false},
		{"not json\n", true},
		{"service unavailable\n", true},
		{"", true},
		{"null", true},
		{`"service starting"`, true},
	} {
		if got := codeless([]byte(row.body)); got != row.codeless {
			t.Errorf("codeless(%s) = %t, want %t", row.body, got, row.codeless)
		}
	}
}

// The writer checkRefusalCodes serves a route through finds a codeless 503 however the route
// writes it: through writeJSON, through http.Error or with a bare WriteHeader. A coded 503 and an
// answer of another status are no codeless refusal. Each row drives a writer directly, so nothing
// is noted for TestMain to fail the run with.
func TestACheckedRouteFindsACodeless503HoweverItIsWritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		write    func(http.ResponseWriter)
		codeless bool
	}{
		{"http.Error", func(w http.ResponseWriter) {
			http.Error(w, "envoy: the message bus did not answer: x", http.StatusServiceUnavailable)
		}, true},
		{"a bare WriteHeader", func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }, true},
		{"writeJSON with no code", func(w http.ResponseWriter) {
			writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "service starting"})
		}, true},
		{"writeJSON with a known code", func(w http.ResponseWriter) {
			writeOutage(w, listenerwire.CodeServiceStarting, "service starting")
		}, false},
		{"http.Error with another status", func(w http.ResponseWriter) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
		}, false},
		{"a 503 after the body began as a 200", func(w http.ResponseWriter) {
			_, _ = w.Write([]byte("ok"))
			w.WriteHeader(http.StatusServiceUnavailable)
		}, false},
	} {
		recorder := httptest.NewRecorder()
		checked := &refusalCheckedWriter{ResponseWriter: recorder}
		row.write(checked)
		if got := checked.codeless(); got != row.codeless {
			t.Errorf("%s: codeless = %t, want %t (status %d, body %q)", row.name, got, row.codeless, recorder.Code, recorder.Body.String())
		}
	}
}

type passedOnWriter struct{ http.ResponseWriter }

func (w passedOnWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestARouteCheckedTwiceJudgesItsAnswerOnce(t *testing.T) {
	t.Parallel()
	var served http.ResponseWriter
	inner := checkRefusalCodes(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served = w }))
	outer := checkRefusalCodes(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(passedOnWriter{w}, r)
	}))
	outer.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if _, ok := served.(passedOnWriter); !ok || !refusalCodesChecked(served) {
		t.Fatalf("the inner route was served %T, want the writer its caller passed, which the outer check already reads", served)
	}
}
