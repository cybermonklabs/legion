package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const listedGateKey = "LEGION-821"

// closedOnChecksRecord is the record of a child the daemon closed on its checks: it stands at
// phase done with the mark of that close, and keeps the status it ended in, since the daemon no
// longer commits done itself. Both listing gates below once read a recorded status of done as the
// finish, which this record never carries.
func closedOnChecksRecord(appliedSeq int64) record.Issue {
	closed := time.Date(2026, 12, 25, 19, 59, 43, 0, time.UTC)
	return record.Issue{Key: listedGateKey, Tree: "LEGION-820", Phase: phase.Done, Status: "testing",
		DispatchStatus: "testing", LastDispatchSeq: appliedSeq, ClosedOnChecksAt: &closed}
}

// listedWrite reads the event log of a child closed on its checks whose listing is ahead, so the
// person's move the listing shows reaches the record. Before, it left such a record alone, because
// the record's status is the status the child ended in and not done.
func TestTheListedWriteOfAChildClosedOnItsChecksReadsItsEventLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded record.Issue
		listed   string
		reads    bool
	}{
		{name: "closed on its checks, the listing ahead with a person's move",
			recorded: closedOnChecksRecord(2), listed: "in_progress", reads: true},
		{name: "closed on its checks, the listing ahead at the status the record holds: a person's round trip lists so",
			recorded: closedOnChecksRecord(2), listed: "testing", reads: true},
		{name: "done committed by the daemon, the listing ahead at the status the record holds",
			recorded: doneRecordOf(2), listed: record.DoneStatus},
		{name: "done committed by the daemon, the listing ahead with a person's move",
			recorded: doneRecordOf(2), listed: "in_progress", reads: true},
		{name: "still verifying, its checks to come",
			recorded: verifyingRecordOf(2), listed: "in_progress", reads: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := &awaitingDispatch{}
			w := &workflowRuntime{dispatch: board}
			listed := intake.DispatchIssue{Key: listedGateKey, Seq: 4, Status: tc.listed}
			if _, err := w.listedWrite(context.Background(), tc.recorded, listed, false); err != nil {
				t.Fatalf("listedWrite = %v", err)
			}
			if read := len(board.afters) > 0; read != tc.reads {
				t.Errorf("the listed write read the event log of %s %d times, want read %t: record %+v, listing %s at %d",
					listedGateKey, len(board.afters), tc.reads, tc.recorded, listed.Status, listed.Seq)
			}
		})
	}
}

// The retry after the boot takes a child closed on its checks through admission again, for the
// same reason: its record has finished with the issue even though its status is not done.
func TestTheRetryAfterTheBootTakesAChildClosedOnItsChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded *record.Issue
		owed     listedWriteOwed
		takes    bool
	}{
		{name: "closed on its checks, the listing ahead", recorded: new(closedOnChecksRecord(2)),
			owed: listedWriteOwed{seq: 4, inWorkflow: true}, takes: true},
		{name: "done committed by the daemon, the listing ahead", recorded: new(doneRecordOf(2)),
			owed: listedWriteOwed{seq: 4, inWorkflow: true}, takes: true},
		{name: "in the workflow, the listing ahead", recorded: new(verifyingRecordOf(2)),
			owed: listedWriteOwed{seq: 4, inWorkflow: true}, takes: true},
		{name: "closed on its checks, the record at the listing's sequence", recorded: new(closedOnChecksRecord(4)),
			owed: listedWriteOwed{seq: 4, inWorkflow: true}},
		{name: "no record", owed: listedWriteOwed{seq: 4, inWorkflow: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := retryTakesLeftOut(tc.owed, tc.recorded); got != tc.takes {
				t.Errorf("retryTakesLeftOut(%+v, %+v) = %t, want %t", tc.owed, tc.recorded, got, tc.takes)
			}
		})
	}
}

func doneRecordOf(appliedSeq int64) record.Issue {
	return record.Issue{Key: listedGateKey, Tree: "LEGION-820", Phase: phase.Done, Status: record.DoneStatus,
		DispatchStatus: record.DoneStatus, LastDispatchSeq: appliedSeq}
}

func verifyingRecordOf(appliedSeq int64) record.Issue {
	return record.Issue{Key: listedGateKey, Tree: "LEGION-820", Phase: phase.Verifying, Status: "testing",
		DispatchStatus: "testing", LastDispatchSeq: appliedSeq}
}

// record.backInItsWork reads StoredWait.PersonMovedAtSeq, which the workflow's Dispatch-event path
// stamps when it applies a status move whose actor is not the daemon. This drives the listing path
// itself — reconcileListing, the listed write, the event log read and the admission pass — to hold
// that a listed write of a person's event records that sequence and a listed write of the daemon's
// own echo records none. Issue.MovedAt cannot carry this: an admission pass stamps it for both,
// which this test measured before the mark moved into the stored wait.
func TestAListedWriteRecordsThePersonMoveSequenceOnlyForAPersonsEvent(t *testing.T) {
	for _, tc := range []struct {
		name               string
		actorKind, actorID string
		listed             string
		moves              bool
	}{
		{name: "a person's move the boot left out", actorKind: "user", actorID: "user:smoke",
			listed: "in_progress", moves: true},
		{name: "the daemon's own echo the boot left out", actorKind: "session", actorID: dispatch.DaemonSession(listedRoot),
			listed: "in_progress"},
		{name: "a person's round trip listed at the status the record already holds", actorKind: "user", actorID: "user:smoke",
			listed: "testing", moves: true},
		{name: "the daemon's own echo listed at the status the record already holds", actorKind: "session",
			actorID: dispatch.DaemonSession(listedRoot), listed: "testing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newClosedOnChecksListingRig(t, tc.actorKind, tc.actorID, tc.listed)
			if err := rig.reconcile(context.Background()); err != nil {
				t.Fatalf("the reconcile of the listing = %v", err)
			}
			after := readIssue(t, rig.direct, listedRoot)
			if after == nil {
				t.Fatal("the issue is gone after the reconcile")
			}
			var stored record.StoredWait
			if err := json.Unmarshal(after.CloseWait, &stored); err != nil {
				t.Fatalf("read the stored wait of %s: %v", listedRoot, err)
			}
			moved := stored.PersonMovedAtSeq > stored.ClosedAtSeq
			t.Logf("MEASURED %s: applied sequence %d, DispatchStatus %q, closed at sequence %d, person moved at sequence %d, moved_at %s",
				tc.name, after.LastDispatchSeq, after.DispatchStatus, stored.ClosedAtSeq, stored.PersonMovedAtSeq, after.MovedAt.UTC())
			if moved != tc.moves {
				t.Errorf("the listed write recorded a move of %s past its close = %t, want %t: closedAtSeq %d, personMovedAtSeq %d",
					listedRoot, moved, tc.moves, stored.ClosedAtSeq, stored.PersonMovedAtSeq)
			}
			// record.ChildOpen is not read here: the rig's issue is a tree of its own, which the
			// predicate answers by its own standing before it reaches the arm for a closed child.
			// TestAnAppliedMovePastTheChecksCloseHoldsTheParentOfThatChild reads the predicate over
			// a member, for this mark and for each of its other states.
		})
	}
}

func newClosedOnChecksListingRig(t *testing.T, actorKind, actorID, listedStatus string) *reconcileRig {
	t.Helper()
	direct, faulted, fault := faultedPools(t)
	logged, log := watchedLog()
	closed := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	// The listed status is the caller's: a person's round trip away and back lists at the status
	// the record already holds, with its away leg in Dispatch's history alone, so the equal-status
	// case is the one that matters most here.
	listing := []dispatch.IssueSummary{{Key: listedRoot, ResolvedRepo: "acme/widgets", Title: listedRoot,
		Status: listedStatus, Rank: "A", HandedOver: true, LastSeq: 2}}
	// issue_key is load-bearing: intake reads the daemon's own actor as the session
	// dispatch.DaemonSession(<the event's issue key>), so an event without it is nobody's daemon.
	event, err := json.Marshal(map[string]any{"seq": 2, "type": "issue.updated", "issue_key": listedRoot,
		"actor": map[string]string{"kind": actorKind, "id": actorID}, "payload": map[string]any{"changed": []string{"status"}}})
	if err != nil {
		t.Fatalf("encode the listed event: %v", err)
	}
	client := &bootClaimDispatch{outboxDispatch: &outboxDispatch{events: []json.RawMessage{event}},
		shown: map[string]dispatch.Issue{}, listing: listing}
	w := catchUpRigOn(t, faulted, client, 1, log)
	w.consumers = bootClaimConsumers(t, direct)
	w.repositories = newRepositories("CAPTURE", ghrepo.Renames{})
	issue := record.Issue{Key: listedRoot, Tree: listedRoot, Project: "CAPTURE", Title: listedRoot,
		Phase: phase.Done, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1, ClosedOnChecksAt: &closed}
	wait, err := json.Marshal(record.StoredWait{Entered: closed.Add(-time.Hour), Closed: &closed, ClosedAtSeq: 1})
	if err != nil {
		t.Fatalf("encode the stored wait: %v", err)
	}
	issue.CloseWait = wait
	putOutboxIssue(t, direct, record.NewStore(), issue)
	seedFixtureRank(t, direct, "CAPTURE", nil, []string{listedRoot}, []string{listedRoot})
	return &reconcileRig{direct: direct, fault: fault, logged: logged, w: w, listing: listing}
}
