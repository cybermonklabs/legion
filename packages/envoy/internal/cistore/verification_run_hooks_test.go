//go:build testhooks

package cistore

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func spoofedVerificationRun(h head) contracts.CIObservation {
	run := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", contracts.GithubActionsAppID)
	run.Owner, run.Repo, run.Number, run.SHA, run.SuiteID = h.owner, h.repo, h.number, h.sha, "100"
	return run
}

// The listener logs a dropped Dispatch verification run of another App only for a write that
// landed: a refused write logs no drop, and the write that lands answers the drop and logs it once,
// naming the head, the run and its App.
func TestADropIsLoggedOnlyForAWriteThatLanded(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, kv := wrapStore(t, conn, 0, WithVerificationApps([]string{windowApp}))
	logs := &logtest.Buffer{}
	s.logger = logging.NewWithWriter("listener", logs)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	spoof := spoofedVerificationRun(h)
	kv.onWrite(func(int) error { return natsgo.ErrAuthorization })
	if decision, err := s.Record(t.Context(), spoof); !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("the refused write answered %q, %v; want the refusal", decision, err)
	}
	if lines := verificationDropLines(t, logs); len(lines) != 0 {
		t.Fatalf("the refused write logged the drop: %v", lines)
	}
	kv.onWrite(nil)
	if decision, err := s.Record(t.Context(), spoof); err != nil || decision != DecisionDropped {
		t.Fatalf("the write that lands answered %q, %v; want %q", decision, err, DecisionDropped)
	}
	lines := verificationDropLines(t, logs)
	if len(lines) != 1 || lines[0]["number"] != h.number || lines[0]["sha"] != h.sha || lines[0]["check_run_id"] != 2.0 || lines[0]["app_id"] != contracts.GithubActionsAppID {
		t.Fatalf("the landed drop logged %v; want one line naming #%s, run 2 and App %s", lines, h.number, contracts.GithubActionsAppID)
	}
	if st, _ := recordRunsStored(t, s); !slices.Equal(st.DroppedRuns["100"], []checkRunID{2}) {
		t.Fatalf("dropped runs = %+v, want run 2 under suite 100", st.DroppedRuns)
	}
}

// A caller whose context ends after the leader of its key's writes took its observation into the
// leader's batch answers the end and logs no drop, though the leader still folds the observation:
// the caller reads nothing the leader's fold writes (run it under -race).
func TestACallerThatLeavesABatchLogsNoDrop(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, _ := wrapStore(t, conn, 0, WithVerificationApps([]string{windowApp}))
	logs := &logtest.Buffer{}
	s.logger = logging.NewWithWriter("listener", logs)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	var calls atomic.Int32
	leaderQueued, queued, detached, release := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.queueHook = func(key string) {
		if key != h.key() {
			return
		}
		switch calls.Add(1) {
		case 1:
			close(leaderQueued)
			<-queued
		case 2:
			close(queued)
		case 3:
			close(detached)
			<-release
		}
	}
	leader := make(chan error, 1)
	go func() {
		_, err := s.Record(t.Context(), recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"))
		leader <- err
	}()
	<-leaderQueued
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() {
		_, err := s.Record(ctx, spoofedVerificationRun(h))
		left <- err
	}()
	<-detached
	cancel()
	close(release)
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that left answered %v, want its context's end", err)
	}
	if err := <-leader; err != nil {
		t.Fatalf("the leader's write: %v", err)
	}
	if st, _ := recordRunsStored(t, s); !slices.Equal(st.DroppedRuns["100"], []checkRunID{2}) {
		t.Fatalf("dropped runs = %+v, want run 2 under suite 100: the leader folds the caller's observation", st.DroppedRuns)
	}
	if lines := verificationDropLines(t, logs); len(lines) != 0 {
		t.Fatalf("the caller that left logged the drop: %v", lines)
	}
}

// A delivery that names no pull request, of a Dispatch verification run of another App, is dropped
// from each record of its commit: each record whose write landed answers the drop and logs it,
// naming that record's head, and a record whose write failed logs nothing. The redelivery answers
// the drop again for each record, the one that already held it included.
func TestAHeldDeliveryLogsEachDropThatLanded(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s, kv := wrapStore(t, conn, 0, WithVerificationApps([]string{windowApp}))
	logs := &logtest.Buffer{}
	s.logger = logging.NewWithWriter("listener", logs)
	first := head{"acme", "widgets", "7", heldCommit}
	second := head{"acme", "widgets", "8", heldCommit}
	for _, h := range []head{first, second} {
		putRecord(t, s, h, func(*State) {})
	}
	kv.onWrite(func(call int) error {
		if call == 2 {
			return natsgo.ErrAuthorization
		}
		return nil
	})
	spoof := spoofedVerificationRun(first)
	spoof.Number = ""
	records, err := s.RecordHeld(t.Context(), spoof)
	want := []HeldRecord{{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionDropped, Changed: true}}
	if !errors.Is(err, natsgo.ErrAuthorization) || !slices.Equal(records, want) {
		t.Fatalf("RecordHeld answered %+v, %v; want %+v beside the refusal", records, err, want)
	}
	lines := verificationDropLines(t, logs)
	if len(lines) != 1 || lines[0]["number"] != first.number || lines[0]["check_run_id"] != 2.0 || lines[0]["app_id"] != contracts.GithubActionsAppID {
		t.Fatalf("the held drops logged %v; want one line naming #%s, run 2 and App %s", lines, first.number, contracts.GithubActionsAppID)
	}
	kv.onWrite(nil)
	records, err = s.RecordHeld(t.Context(), spoof)
	want = []HeldRecord{
		{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionDropped},
		{CIHead: contracts.CIHead{Owner: second.owner, Repo: second.repo, Number: second.number, SHA: second.sha}, Decision: DecisionDropped, Changed: true},
	}
	if err != nil || !slices.Equal(records, want) {
		t.Fatalf("the redelivery answered %+v, %v; want %+v", records, err, want)
	}
	if lines := verificationDropLines(t, logs); len(lines) != 3 || lines[1]["number"] != first.number || lines[2]["number"] != second.number {
		t.Fatalf("the held drops logged %v; want the redelivery's drop of #%s and #%s after the first", lines, first.number, second.number)
	}
}
