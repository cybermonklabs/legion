package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A store that answers a 503 route's write or read names why in the answer's code: a record that
// changed under the request is store_conflict, and so is a write that gave up because the record
// changed under each of its attempts, though its error keeps the bus-unanswered words deployed
// clients read; one that does not decode is malformed_record. A refusal of what the caller sent is
// no outage, so it names none.
func TestAStoreAnswerNamesItsCauseInItsCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"a record removed under the request", fmt.Errorf("read session registration: %w", nats.ErrKeyNotFound), http.StatusServiceUnavailable, listenerwire.CodeStoreConflict},
		{"a record rewritten under the request", fmt.Errorf("refresh role claimant registration: %w", nats.ErrKeyRevisionMismatch), http.StatusServiceUnavailable, listenerwire.CodeStoreConflict},
		{"a role claim that does not decode", fmt.Errorf("read role r's claim: %w", store.ErrMalformedRoleClaim), http.StatusServiceUnavailable, listenerwire.CodeMalformedRecord},
		{"an interest record that does not decode", fmt.Errorf("read the interest record: %w", store.ErrMalformedInterest), http.StatusServiceUnavailable, listenerwire.CodeMalformedRecord},
		{"a session write that gave up under conflicting writes", fmt.Errorf("write the session record: %w", session.ErrWriteConflict), http.StatusServiceUnavailable, listenerwire.CodeStoreConflict},
		{"an interest merge that gave up under conflicting writes", fmt.Errorf("write the interest record: %w", store.ErrInterestTopicsNotMerged), http.StatusServiceUnavailable, listenerwire.CodeStoreConflict},
		{"an interest removal that gave up under conflicting writes", fmt.Errorf("write the interest record: %w", store.ErrInterestTopicsNotRemoved), http.StatusServiceUnavailable, listenerwire.CodeStoreConflict},
		{"a registration every plan of which was outrun", fmt.Errorf("register the interest: %w", store.ErrInterestPlanConflict), http.StatusServiceUnavailable, listenerwire.CodeStoreConflict},
		{"control: a bus that did not answer", fmt.Errorf("write the session record: %w", nats.ErrTimeout), http.StatusServiceUnavailable, listenerwire.CodeBusUnanswered},
		{"control: a write the bus refused", fmt.Errorf("%w: bad key", bus.ErrRefused), http.StatusBadRequest, ""},
		{"control: a write too large", fmt.Errorf("%w: past the bucket's bound", bus.ErrTooLarge), http.StatusRequestEntityTooLarge, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			writeStoreError(context.Background(), recorder, row.err, http.StatusServiceUnavailable)
			var answer listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
			}
			if recorder.Code != row.status || answer.Code != row.code {
				t.Fatalf("answered %d %s, want %d with code %q", recorder.Code, recorder.Body.String(), row.status, row.code)
			}
		})
	}
}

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

// A request whose writer already passes through checkRefusalCodes, under writers that wrap it, is
// not checked a second time, so one codeless 503 is noted once.
func TestARouteCheckedTwiceJudgesItsAnswerOnce(t *testing.T) {
	t.Parallel()
	var served http.ResponseWriter
	inner := checkRefusalCodes(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served = w }))
	outer := checkRefusalCodes(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(&recordedResponse{ResponseWriter: w}, r)
	}))
	outer.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	wrapped, ok := served.(*recordedResponse)
	if !ok {
		t.Fatalf("the inner route was served %T, want the *recordedResponse its caller passed: a second check would judge the answer twice", served)
	}
	if _, ok := wrapped.ResponseWriter.(*refusalCheckedWriter); !ok || !refusalCodesChecked(served) {
		t.Fatalf("the writer under the inner route is %T, want the outer check's *refusalCheckedWriter", wrapped.ResponseWriter)
	}
}

// A registration that waits out its request for the lock another registration of the same session
// holds names that lock in its code: it never asked the bus, so bus_unanswered would send an
// operator to the wrong place. Its error keeps the words deployed clients read.
func TestARegistrationThatWaitsOutTheSessionsLockNamesTheLock(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_lock_held"
	unlock, err := rig.deps.consumers.registrationLocks.lockWithin(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("hold %s's registration lock: %v", sessionID, err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, subscribeRoute, strings.NewReader(consumerRegistration(sessionID, "epoch-1"))).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	subscribeHandler(rig.deps, "test-machine", rig.harness.config.logger)(recorder, r)
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusServiceUnavailable ||
		recorder.Header().Get("Retry-After") != "1" || answer.Code != listenerwire.CodeRegistrationLockHeld ||
		!strings.HasPrefix(answer.Error, busUnansweredPrefix+": ") {
		t.Fatalf("the registration that waited out %s's lock answered %d (Retry-After %q) %s, want 503, Retry-After 1, code %s and the bus-unanswered words",
			sessionID, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), listenerwire.CodeRegistrationLockHeld)
	}
}
