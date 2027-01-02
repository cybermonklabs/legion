package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	signedInRead   = "/v1/sessions?machine="
	signedInStatus = http.StatusBadRequest
)

func eventPublisherBounds(t *testing.T) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}

func recordTime(t *testing.T, record map[string]any, key string) time.Time {
	t.Helper()
	text, ok := record[key].(string)
	if !ok {
		t.Fatalf("record %v has no time %s", record, key)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("record %v: %s %q: %v", record, key, text, err)
	}
	return at
}

type roleBudgetResponse struct {
	*httptest.ResponseRecorder
	now       func() time.Time
	writtenAt time.Time
}

func (w *roleBudgetResponse) WriteHeader(status int) {
	if w.writtenAt.IsZero() {
		w.writtenAt = w.now()
	}
	w.ResponseRecorder.WriteHeader(status)
}

func startBudgetAnswer(fake *clocktest.Fake, handler http.HandlerFunc, req *http.Request) <-chan *roleBudgetResponse {
	answered := make(chan *roleBudgetResponse, 1)
	go func() {
		recorder := &roleBudgetResponse{ResponseRecorder: httptest.NewRecorder(), now: fake.Now}
		handler.ServeHTTP(recorder, req)
		answered <- recorder
	}()
	return answered
}

func markBeforeBudget(t *testing.T, fake *clocktest.Fake, what string, deadline time.Time) {
	t.Helper()
	before := deadline.Add(-time.Nanosecond)
	marker := fake.After(before.Sub(fake.Now()))
	fake.Set(before)
	testwait.Receive(t, "the marker just before "+what+" expires", marker)
}

func wantAnswerAtBudget(t *testing.T, what string, deadline time.Time, answer *roleBudgetResponse) {
	t.Helper()
	if !answer.writtenAt.Equal(deadline) {
		t.Fatalf("%s wrote status %d at %s, want %s: %s", what, answer.Code, answer.writtenAt, deadline, answer.Body)
	}
}

func listenerOrigin(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) }

const readyLine = `"msg":"envoy-listener ready (NATS connected)"`
