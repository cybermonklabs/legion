//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARegistrationWhoseInterestHeadAnswersUnknownIsRefusedAndStoresNothing(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	refusal := &causeWriteFault{}
	rig := newSessionConsumerRigOnHarness(t, newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithBucketWrap(refusal.wrap)}), url, url, nil, nil)
	const (
		sessionID = "ses_unknown_interest_head"
		topic     = "notifications.team.unknown-head"
	)
	registration := consumerRegistration(sessionID, "epoch-1", topic)

	refusal.arm(sessionID, &jetstream.APIError{Code: http.StatusBadRequest, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 7"})
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON(subscribeRoute, registration))
	if refusal.takenCount() != 1 {
		t.Fatalf("the plant did not take: the registration (answered %d %s) sent no head of %s's interest record", recorder.Code, recorder.Body.String(), sessionID)
	}
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %d %s: %v", recorder.Code, recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		!strings.Contains(answer.Error, bus.ErrWriteUnknown.Error()) || strings.Contains(answer.Error, store.ErrInterestPlanConflict.Error()) {
		t.Fatalf("the registration whose interest head answered unknown was answered %d, Retry-After %q, %s; want 503, Retry-After 1 and an error naming %q and not %q",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), bus.ErrWriteUnknown, store.ErrInterestPlanConflict)
	}
	rig.requireNothingWritten(t, sessionID)
	if row, cached := rig.harness.registry.Cached(sessionID); cached {
		t.Fatalf("the listener holds %s's row %+v after a registration whose interest head answered unknown", sessionID, row)
	}

	rig.subscribe(t, registration)
	row, err := rig.harness.registry.Get(testwait.Context(t), sessionID)
	if err != nil || !slices.Contains(row.Topics, topic) {
		t.Fatalf("the session's next registration stored %+v (%v), want a row that holds %s", row, err, topic)
	}
	rig.entry(t, sessionID)
}
