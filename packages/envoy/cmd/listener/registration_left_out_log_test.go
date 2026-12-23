package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

//nolint:paralleltest // it swaps the clock and memory of registrationLeftOutLogs, the one limiter of every registration in the process (leftOutLogLimiter.isolate), and asserts on the lines that limiter lets through.
func TestARegistrationLogsALeftOutTopicOncePerSessionAndTopicAnHour(t *testing.T) {
	const (
		leftLine = "listener left a topic out of the session's consumer filter"
		first    = "ses_registration_log_first"
		second   = "ses_registration_log_second"
		topic    = "*.team.registration-log-a"
		other    = "*.team.registration-log-b"
		kept     = "notifications.team.registration-log-kept"
	)
	clk := clocktest.New(time.Now())
	t.Cleanup(registrationLeftOutLogs.isolate(clk.Now))
	rig := newSessionConsumerRig(t)
	onStillClock(rig.deps, rig.harness.sessionClock)
	register := func(t *testing.T, sessionID string, named []string, topics ...string) map[string]int {
		t.Helper()
		before := rig.harness.logs.Len()
		var answer interestSubscribeAnswer
		if err := json.Unmarshal([]byte(rig.post(t, "/v1/interests/subscribe", consumerRegistration(sessionID, "e", topics...))), &answer); err != nil {
			t.Fatalf("decode the registration's answer: %v", err)
		}
		for _, topic := range named {
			if !strings.Contains(strings.Join(answer.Warnings, "\n"), topic+" was not registered: ") {
				t.Errorf("the answer to %s's registration %q does not name %s", sessionID, answer.Warnings, topic)
			}
		}
		logs := rig.harness.logs.String()[before:]
		lines := map[string]int{}
		for _, topic := range []string{topic, other} {
			lines[topic] = len(linesIn(logs, leftLine, map[string]any{"session_id": sessionID, "topic": topic, "from": "registration"}))
		}
		return lines
	}

	logged := 0
	for range 3 {
		logged += register(t, first, []string{topic}, topic, kept)[topic]
	}
	if logged != 1 {
		t.Errorf("three registrations of %s naming %s logged %d lines, want one", first, topic, logged)
	}
	if got := register(t, first, []string{topic, other}, topic, other, kept); got[other] != 1 || got[topic] != 0 {
		t.Errorf("a second topic of %s inside the window logged %v, want one line for %s and none more for %s", first, got, other, topic)
	}
	if got := register(t, second, []string{topic}, topic, kept); got[topic] != 1 {
		t.Errorf("a second session on %s inside the window logged %d lines, want its own one", topic, got[topic])
	}
	clk.Advance(registrationLeftOutLogWindow + time.Second)
	if got := register(t, first, []string{topic}, topic, kept); got[topic] != 1 {
		t.Errorf("past the window, %s's %s logged %d lines, want one again", first, topic, got[topic])
	}
}

//nolint:paralleltest // it gives the process's one registration limiter a memory of its own (registrationLeftOutLogs.isolate), which every registration of the process reads.
func TestARegistrationWhoseEntryWriteFailsStillLogsTheTopicsItLeftOut(t *testing.T) {
	const (
		leftLine  = "listener left a topic out of the session's consumer filter"
		sessionID = "ses_registration_log_entry_fails"
		leftOut   = "*.team.registration-log-entry-fails"
		kept      = "notifications.team.registration-log-entry-kept"
	)
	t.Cleanup(registrationLeftOutLogs.isolate(clocktest.New(time.Now()).Now))
	rig := newSessionConsumerRig(t)
	onStillClock(rig.deps, rig.harness.sessionClock)
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{leftOut}); err != nil {
		t.Fatalf("store the earlier build's row: %v", err)
	}
	stored, _, err := rig.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || !slices.Contains(stored.Topics, leftOut) {
		t.Fatalf("control: the row before the registration holds %v (%v), want %s among its topics", stored.Topics, err, leftOut)
	}
	if err := rig.harness.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine"}); err != nil {
		t.Fatalf("store the earlier build's session entry: %v", err)
	}
	rig.harness.sessions.StopWatch()
	swapSessionBucket(t, rig.deps.consumers, rig.harness.sessions, func(kv nats.KeyValue) nats.KeyValue {
		return refusingEntryKV{KeyValue: kv, before: func() {}}
	})

	before := rig.harness.logs.Len()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(consumerRegistration(sessionID, "e", kept))))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "session registry unavailable") {
		t.Fatalf("status = %d, body = %s; want the 503 of a session entry that could not be written", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), leftOut) {
		t.Errorf("the 503 names %s: %s; this row holds that the answer names nothing and the line says it", leftOut, recorder.Body.String())
	}
	logs := rig.harness.logs.String()[before:]
	if lines := linesIn(logs, leftLine, map[string]any{"session_id": sessionID, "topic": leftOut, "from": "registration"}); len(lines) != 1 {
		t.Errorf("the registration whose entry write failed logged %d lines for %s, want one; log:\n%s", len(lines), leftOut, logs)
	}
	stored, _, err = rig.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || slices.Contains(stored.Topics, leftOut) || !slices.Contains(stored.Topics, kept) {
		t.Errorf("the row after the registration holds %v (%v), want %s and no %s: the pass stored the row without the topic it left out", stored.Topics, err, kept, leftOut)
	}
}
