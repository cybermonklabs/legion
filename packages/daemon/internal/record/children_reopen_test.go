package record

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

// A child the daemon closed on its checks keeps the status it ended in until Dispatch's close
// arrives, so its record never reaches done in that interval. A person's todo in that interval is
// a reopen the record has not applied yet, and it holds the parent as it does on a child the
// daemon committed done itself; a check-closed child nobody reopened holds it no longer.
func TestAPersonsTodoOnAChildClosedOnItsChecksHoldsItsParentUntilItsRecordTakesIt(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-790", "LEGION-791"
	closedAt := time.Date(2026, 12, 25, 19, 59, 43, 0, time.UTC)
	for _, tc := range []struct {
		name, status, dispatch string
		closedOnChecks         bool
		row                    string
		seq                    int64
		open                   bool
	}{
		{name: "closed on its checks, a person's todo the record has not applied", status: "testing", dispatch: "testing",
			closedOnChecks: true, row: "todo", seq: 42, open: true},
		{name: "closed on its checks in retro, a person's todo the record has not applied", status: "retro", dispatch: "retro",
			closedOnChecks: true, row: "todo", seq: 42, open: true},
		{name: "closed on its checks, the todo its record applied", status: "testing", dispatch: "todo",
			closedOnChecks: true, row: "todo", seq: 40},
		{name: "closed on its checks, no reopen", status: "testing", dispatch: "testing",
			closedOnChecks: true, row: "testing", seq: 42},
		{name: "closed on its checks, an older todo", status: "testing", dispatch: "testing",
			closedOnChecks: true, row: "todo", seq: 39},
		{name: "done committed by the daemon, a person's todo the record has not applied", status: DoneStatus, dispatch: "testing",
			row: "todo", seq: 42, open: true},
		{name: "at phase done with no close of its own, a person's todo", status: "testing", dispatch: "testing",
			row: "todo", seq: 42, open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done,
				Status: tc.status, DispatchStatus: tc.dispatch, LastDispatchSeq: 40}
			if tc.closedOnChecks {
				recorded.ClosedOnChecksAt = &closedAt
			}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.row, Seq: tc.seq}
			if got := ChildOpen(row, &recorded); got != tc.open {
				t.Errorf("ChildOpen(%+v, %+v) = %t, want %t", row, recorded, got, tc.open)
			}
			pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
			waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded})
			if _, held := waits[parent]; held != tc.open {
				t.Errorf("childWaits = %+v, want %s held %t", waits, parent, tc.open)
			}
		})
	}
}

// The reopen arm reads a person's todo, and only that. The daemon writes in_progress itself and
// writes no testing, needs_review or retro (INFRA-3570); those reach the mirror only as echoes of
// writes an earlier release made. A status newer in the mirror than the one the record applied is
// such an echo catching up with a close, not a person taking the child back. The record applies
// Dispatch's close before it reads such a row as a reopen.
func TestOnlyATodoReopensAChildClosedOnItsChecksBeforeItsRecordAppliesTheClose(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-800", "LEGION-801"
	closedAt := time.Date(2026, 12, 25, 19, 59, 43, 0, time.UTC)
	for _, status := range []string{"in_progress", "testing", "needs_review", "retro", "future_status"} {
		t.Run("before the close echo/"+status, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: "testing",
				DispatchStatus: "testing", LastDispatchSeq: 40, ClosedOnChecksAt: &closedAt}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: status, Seq: 42}
			if ChildOpen(row, &recorded) {
				t.Errorf("ChildOpen(%+v, %+v) = true, want the daemon's own echo read as the close catching up", row, recorded)
			}
		})
		t.Run("after the close echo/"+status, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done, Status: DoneStatus,
				DispatchStatus: DoneStatus, LastDispatchSeq: 40, ClosedOnChecksAt: &closedAt}
			row := DispatchIssueRow{Key: child, Parent: parent, Status: status, Seq: 42}
			if !ChildOpen(row, &recorded) {
				t.Errorf("ChildOpen(%+v, %+v) = false, want a move after the applied close to hold its parent", row, recorded)
			}
		})
	}
}

// A child the daemon closed on its checks is back in its work once its record has applied a
// Dispatch event past the sequence that close closed at, which closeOnChecks stamps into the
// stored wait. A person's move that the record applied is such an event, whatever status it
// carries, so it holds the parent where a status the record has not applied cannot: such a row can
// be the late echo of a write an earlier release made, and only an applied event says the move was real.
func TestAnAppliedMovePastTheChecksCloseHoldsTheParentOfThatChild(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-810", "LEGION-811"
	closedAt := time.Date(2026, 12, 25, 19, 59, 43, 0, time.UTC)
	const closedAtSeq = 2
	for _, tc := range []struct {
		name, status, dispatch string
		applied                int64
		stamped                int64
		personMoved            int64
		row                    string
		seq                    int64
		open                   bool
	}{
		{name: "a person's testing round trip the record applied", status: "testing", dispatch: "testing",
			applied: 4, stamped: closedAtSeq, personMoved: 4, row: "testing", seq: 4, open: true},
		{name: "the same, after the retry listing applied it", status: "testing", dispatch: "testing",
			applied: 4, stamped: closedAtSeq, personMoved: 4, row: "testing", seq: 4, open: true},
		{name: "the daemon's own testing echo the boot left out and the retry applied", status: "testing", dispatch: "testing",
			applied: 4, stamped: closedAtSeq, row: "testing", seq: 4},
		{name: "the daemon's own late testing echo after the boot", status: "testing", dispatch: "testing",
			applied: 3, stamped: closedAtSeq, row: "testing", seq: 3},
		{name: "the daemon's own retro echo after the boot, at a status of its own", status: "retro", dispatch: "retro",
			applied: 5, stamped: closedAtSeq, row: "retro", seq: 5},
		{name: "the daemon's echo past a person's move the close knew about", status: "testing", dispatch: "testing",
			applied: 5, stamped: closedAtSeq, personMoved: closedAtSeq, row: "testing", seq: 5},
		{name: "a person's move, then the daemon's echo past it", status: "testing", dispatch: "testing",
			applied: 5, stamped: closedAtSeq, personMoved: 3, row: "testing", seq: 5, open: true},
		{name: "a person's in_progress the record has not applied", status: "testing", dispatch: "testing",
			applied: closedAtSeq, stamped: closedAtSeq, row: "in_progress", seq: 3},
		{name: "a person's todo the record has not applied", status: "testing", dispatch: "testing",
			applied: closedAtSeq, stamped: closedAtSeq, row: "todo", seq: 3, open: true},
		{name: "nobody moved it: the record stands at the sequence its close closed at", status: "testing", dispatch: "testing",
			applied: closedAtSeq, stamped: closedAtSeq, row: "testing", seq: closedAtSeq},
		{name: "the applied event took it out of the workflow", status: DoneStatus, dispatch: DoneStatus,
			applied: 4, stamped: closedAtSeq, personMoved: 4, row: "testing", seq: 4},
		{name: "a person's move the close already knew about", status: "testing", dispatch: "testing",
			applied: 4, stamped: closedAtSeq, row: "testing", seq: 4},
		{name: "a stored wait written before the close stamped its sequence", status: "testing", dispatch: "testing",
			applied: 4, personMoved: 4, row: "testing", seq: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: ParentOf(parent), Phase: phase.Done,
				Status: tc.status, DispatchStatus: tc.dispatch, LastDispatchSeq: tc.applied, ClosedOnChecksAt: &closedAt}
			recorded.CloseWait = storedWaitClosedAt(t, closedAt, tc.stamped, tc.personMoved)
			row := DispatchIssueRow{Key: child, Parent: parent, Status: tc.row, Seq: tc.seq}
			if got := ChildOpen(row, &recorded); got != tc.open {
				t.Errorf("ChildOpen(%+v, applied %d, closed at %d, person moved at %d) = %t, want %t",
					row, tc.applied, tc.stamped, tc.personMoved, got, tc.open)
			}
			pass := &passChain{issues: []Issue{{Key: parent, Tree: parent, Phase: phase.Implementing, Status: "in_progress"}}}
			waits := childWaits(pass, map[string][]DispatchIssueRow{parent: {row}}, map[string]Issue{child: recorded})
			if _, held := waits[parent]; held != tc.open {
				t.Errorf("childWaits = %+v, want %s held %t", waits, parent, tc.open)
			}
		})
	}
}

func storedWaitClosedAt(t *testing.T, closed time.Time, seq, personMoved int64) json.RawMessage {
	t.Helper()
	stored := StoredWait{Entered: closed.Add(-time.Hour), Closed: &closed, ClosedAtSeq: seq, PersonMovedAtSeq: personMoved}
	encoded, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("encode the stored wait: %v", err)
	}
	return encoded
}
