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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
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

// codeless finds the 503 body requireRefusalCode holds a route to: one that holds an error and
// names no code listenerwire exports, so an empty code, a blank one or one no client knows. A body
// with a known code, or with no error at all, is no codeless refusal.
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
		{`not json`, false},
	} {
		if got := codeless([]byte(row.body)); got != row.codeless {
			t.Errorf("codeless(%s) = %t, want %t", row.body, got, row.codeless)
		}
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
