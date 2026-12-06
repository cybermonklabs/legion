package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestTheOutputStateProtocolCarriesIdentifiersButNeverErrorText(t *testing.T) {
	t.Parallel()
	const sentinel = "private-response-body-and-error-sentinel"
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		err  error
		code string
	}{
		{"response body", &dispatch.Error{Status: 503, Code: "STATE_UNAVAILABLE", Message: sentinel}, "STATE_UNAVAILABLE"},
		{"error", errors.New(sentinel), "STATE_UNREAD"},
		{"cancelled", context.Canceled, "STATE_UNREAD"},
		{"successful", nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			frame := outputFrame(privacy.Read{At: at, Privacy: dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPrivate, ClosingSince: &at, PublicSince: &at, RouteNotServed: true}, Err: row.err})
			encoded, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), sentinel) {
				t.Fatalf("state pipe contains a response body/error: %s", encoded)
			}
			var replay outputRead
			if err := json.Unmarshal(encoded, &replay); err != nil {
				t.Fatal(err)
			}
			if replay.Success != (row.err == nil) || replay.Code != row.code || replay.State != dispatch.PrivacyPrivate || !replay.At.Equal(at) || replay.ClosingSince == nil || !replay.ClosingSince.Equal(at) || replay.PublicSince == nil || !replay.PublicSince.Equal(at) || !replay.RouteNotServed {
				t.Fatalf("state frame lost a deciding-read identifier: %+v", replay)
			}
		})
	}
}

func TestTheOutputParentLogsChangesAndRecoveryNotEveryPoll(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	closing, changedClosing := at.Add(time.Minute), at.Add(2*time.Minute)
	public, changedPublic := at.Add(3*time.Minute), at.Add(4*time.Minute)
	var frames strings.Builder
	encode := json.NewEncoder(&frames)
	for i, frame := range []outputRead{
		{Success: true, State: dispatch.PrivacyPublic},
		{Success: true, State: dispatch.PrivacyPublic},
		{Code: "STATE_UNAVAILABLE"},
		{Success: true, State: dispatch.PrivacyPublic},
		{Success: true, State: dispatch.PrivacyClosing, ClosingSince: &closing},
		{Success: true, State: dispatch.PrivacyClosing, ClosingSince: &closing},
		{Success: true, State: dispatch.PrivacyClosing, ClosingSince: &changedClosing},
		{Success: true, State: dispatch.PrivacyPublic, PublicSince: &public},
		{Success: true, State: dispatch.PrivacyPublic, PublicSince: &public},
		{Success: true, State: dispatch.PrivacyPublic, PublicSince: &changedPublic},
	} {
		frame.At = at.Add(time.Duration(i) * time.Second)
		if err := encode.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}
	var log testlog.Buffer
	gate := privacy.NewOutputGate(privacy.OutputOptions{Output: &log})
	acknowledged := 0
	readOutputStates(strings.NewReader(frames.String()), gate, "ACME", func() { acknowledged++ })
	if acknowledged != 9 {
		t.Fatalf("successful reads acknowledged = %d, want 9", acknowledged)
	}
	if changed := strings.Count(log.String(), `"msg":"privacy: the project state was read"`); changed != 6 {
		t.Fatalf("state-change records = %d, want 6 (first, recovery, four transitions): %s", changed, log.String())
	}
	if failed := strings.Count(log.String(), `"msg":"privacy: the state read failed; project work is held"`); failed != 1 {
		t.Fatalf("failed-read records = %d, want 1: %s", failed, log.String())
	}
}
