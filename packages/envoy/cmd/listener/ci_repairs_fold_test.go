package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// failingStore is a ciRepairsStore whose every write answers err and counts itself.
type failingStore struct {
	err    error
	writes int
}

func (s *failingStore) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	s.writes++
	return nil, s.err
}

func (s *failingStore) RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error) {
	s.writes++
	return 0, s.err
}

func (s *failingStore) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	s.writes++
	return nil, s.err
}
func (s *failingStore) NoteDroppedRun(context.Context, contracts.CIObservation) error {
	s.writes++
	return s.err
}

func (s *failingStore) NoteJobAttempt(context.Context, contracts.JobAttempt) error {
	s.writes++
	return s.err
}

// settledMessage keeps how the fold settled it.
type settledMessage struct {
	acked, nacked int
	delay         time.Duration
}

func (m *settledMessage) Ack() error { m.acked++; return nil }

func (m *settledMessage) NakWithDelay(d time.Duration) error {
	m.nacked++
	m.delay = d
	return nil
}

// An answer whose write failed is handed back to be folded again after the retry pause, unless the
// write was refused for a record's bounds, which no try changes, or it succeeded: those, like an
// answer the fold cannot read, are acknowledged. A copy that cannot be served yet (kvwatch's
// ErrRefilling) is a failed write like any other.
func TestARepairAnswerWhoseWriteFailedIsHandedBack(t *testing.T) {
	t.Parallel()
	body := json.RawMessage(`{"id":11,"name":"build","head_sha":"c1a5e000000000000000000000000000000000c1","status":"completed",` +
		`"conclusion":"success","started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`)
	answer := func(t *testing.T) []byte {
		t.Helper()
		data, err := json.Marshal(contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubCheckRun, Repo: repairRepo, ObjectID: 11, Attempt: 1, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
			Boundary: 1, BoundaryEpoch: 1, ReadAt: time.Date(2026, 12, 20, 1, 10, 0, 0, time.UTC), Status: 200, Phase: contracts.RepairPhaseObject,
			ListingLast: true, ListingResult: contracts.ListingChanged, Body: body,
		}))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, tc := range []struct {
		name     string
		err      error
		acked    bool
		envelope []byte
	}{
		{name: "a write that succeeded", acked: true},
		{name: "a write a record's bounds refused", err: bus.ErrTooLarge, acked: true},
		{name: "a copy that cannot be served yet", err: kvwatch.ErrRefilling, acked: false},
		{name: "any other failed write", err: errors.New("the CI bucket did not answer"), acked: false},
		{name: "a message that is no envelope", err: errors.New("never written"), acked: true, envelope: []byte("{")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &failingStore{err: tc.err}
			r := &ciRepairs{store: store, verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil)), retry: 7 * time.Second}
			data := tc.envelope
			if data == nil {
				data = answer(t)
			}
			msg := &settledMessage{}
			r.settle(msg, r.fold(t.Context(), contracts.GithubCIRepairSubject("example-org", "example-repo"), data))
			switch {
			case tc.acked && (msg.acked != 1 || msg.nacked != 0):
				t.Fatalf("acked %d and handed back %d times after %d writes, want acknowledged once", msg.acked, msg.nacked, store.writes)
			case !tc.acked && (msg.nacked != 1 || msg.acked != 0 || msg.delay != 7*time.Second):
				t.Fatalf("acked %d and handed back %d times (delay %s) after %d writes, want handed back once after the 7s retry pause", msg.acked, msg.nacked, msg.delay, store.writes)
			}
			if tc.envelope == nil && store.writes != 1 {
				t.Fatalf("the fold wrote %d times, want once", store.writes)
			}
		})
	}
}
