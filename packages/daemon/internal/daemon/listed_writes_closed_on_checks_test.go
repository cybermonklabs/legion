package daemon

import (
	"context"
	"testing"
	"time"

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
		{name: "closed on its checks, the listing ahead at the status the record holds",
			recorded: closedOnChecksRecord(2), listed: "testing"},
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
