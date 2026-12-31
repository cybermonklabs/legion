package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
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
			listed := intake.DispatchIssue{Key: listedGateKey, Seq: 4, Status: tc.listed}
			w := &workflowRuntime{dispatch: closeReceiptDispatch{awaitingDispatch: board, revision: listed.Seq}}
			if _, err := w.listedWrite(context.Background(), tc.recorded, listed); err != nil {
				t.Fatalf("listedWrite = %v", err)
			}
			if read := len(board.afters) > 0; read != tc.reads {
				t.Errorf("the listed write read the event log of %s %d times, want read %t: record %+v, listing %s at %d",
					listedGateKey, len(board.afters), tc.reads, tc.recorded, listed.Status, listed.Seq)
			}
		})
	}
}

// closeReceiptDispatch answers the close receipt Dispatch's client reads for a child listed done
// (dispatch.HTTPClient.FoldCloseSequence) as Dispatch answers it for a close that is no fold: no
// fold sequence, at the revision the listing shows.
type closeReceiptDispatch struct {
	*awaitingDispatch
	revision int64
}

func (d closeReceiptDispatch) FoldCloseSequence(context.Context, string) (int64, int64, error) {
	return 0, d.revision, nil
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

// pendingCloseRecord is the record of a child whose step list reached done: it stands at phase done
// with the status it ended in, and no writer stamps ClosedOnChecksAt before Dispatch's verified
// close arrives. Its queued close request is what says the daemon finished with it.
func pendingCloseRecord(key string, generation uint64, appliedSeq int64) record.Issue {
	return record.Issue{Key: key, Tree: "LEGION-820", Phase: phase.Done, Status: "in_progress",
		DispatchStatus: "in_progress", Generation: generation, LastDispatchSeq: appliedSeq}
}

func queueStatusWrite(t *testing.T, pool *store.Pool, issue string, write record.StatusWrite) {
	t.Helper()
	row, err := record.NewOutboxRow(issue, write, time.Now())
	if err != nil {
		t.Fatalf("build the status row of %s: %v", issue, err)
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the status row of %s: %v", issue, err)
	}
}

// A child that waits for Dispatch's verified close carries no ClosedOnChecksAt: that mark's old
// producer, the daemon's close on its checks, is gone. Its retained close request of the current
// generation stands in for it, so a listing ahead at the status the record holds still reads the
// event log, where a person's round trip shows; a close request of an earlier generation is a
// stale one and stands in for nothing.
func TestTheListedWriteOfAChildWhoseCloseRequestWaitsReadsItsEventLog(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	for _, tc := range []struct {
		name   string
		key    string
		queued []record.StatusWrite
		reads  bool
	}{
		{name: "its close request of this generation queued", key: "LEGION-831",
			queued: []record.StatusWrite{record.CloseRequest("in_progress", "", 2)}, reads: true},
		{name: "no close request queued", key: "LEGION-832"},
		{name: "only a stale close request of the generation before", key: "LEGION-833",
			queued: []record.StatusWrite{record.CloseRequest("in_progress", "", 1)}},
		{name: "only an ordinary status row queued", key: "LEGION-834",
			queued: []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "todo", "")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, write := range tc.queued {
				queueStatusWrite(t, pool, tc.key, write)
			}
			board := &awaitingDispatch{}
			w := &workflowRuntime{dispatch: board, pool: pool, records: record.NewStore()}
			listed := intake.DispatchIssue{Key: tc.key, Seq: 4, Status: "in_progress"}
			if _, err := w.listedWrite(context.Background(), pendingCloseRecord(tc.key, 2, 2), listed); err != nil {
				t.Fatalf("listedWrite = %v", err)
			}
			if read := len(board.afters) > 0; read != tc.reads {
				t.Errorf("the listed write of %s read its event log %d times, want read %t", tc.key, len(board.afters), tc.reads)
			}
		})
	}
}

// A person's move away from the status a closing child ended in and back to it lists at that same
// status, as the daemon's own echo of it does. Only Dispatch's event history tells the two apart:
// the listed write reports the actor of the newest status change, a person for the round trip and
// the daemon for its echo, and the fact the listing applies carries that actor.
func TestAListedWriteTellsAPersonsRoundTripFromTheDaemonsEchoByTheEventHistory(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	for _, tc := range []struct {
		name, key, kind string
		person          bool
	}{
		{name: "a person's round trip", key: "LEGION-841", kind: "user", person: true},
		{name: "the daemon's own echo", key: "LEGION-842", kind: "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queueStatusWrite(t, pool, tc.key, record.CloseRequest("in_progress", "", 2))
			actor := map[string]string{"kind": tc.kind, "id": "user:smoke"}
			if !tc.person {
				actor["id"] = dispatch.DaemonSession(tc.key)
			}
			var events []json.RawMessage
			for i, status := range []string{"todo", "in_progress"} {
				event, err := json.Marshal(map[string]any{"seq": int64(3 + i), "type": "issue.updated", "issue_key": tc.key, "actor": actor,
					"payload": map[string]any{"status": status, "changed": []string{"status"}}})
				if err != nil {
					t.Fatal(err)
				}
				events = append(events, event)
			}
			board := &awaitingDispatch{events: events}
			w := &workflowRuntime{dispatch: board, pool: pool, records: record.NewStore()}
			listed := intake.DispatchIssue{Key: tc.key, Seq: 4, Status: "in_progress"}
			change, err := w.listedWrite(context.Background(), pendingCloseRecord(tc.key, 2, 2), listed)
			if err != nil {
				t.Fatalf("listedWrite = %v", err)
			}
			if change == nil {
				t.Fatalf("the listed write of %s found no status change in the history %d events long", tc.key, len(events))
			}
			if got := change.Person() != ""; got != tc.person || change.DaemonActor == tc.person || change.Seq != 4 {
				t.Errorf("the listed write of %s reported %+v: person %t, want person %t and the daemon's actor %t at sequence 4",
					tc.key, change, got, tc.person, !tc.person)
			}
		})
	}
}
