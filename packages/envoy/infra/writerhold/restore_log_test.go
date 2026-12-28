package writerhold

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// requireAbortEndsTheReleasedHold runs `hold abort` on hold id, whose row was restored released
// with its hold id while its journal shows prepare, and requires it to end the hold: the abort's
// done entry written, the hold's cohort record deleted, the row still released, and every later
// command refused, since the hold has ended.
func (h *heldStack) requireAbortEndsTheReleasedHold(id string) {
	h.t.Helper()
	ctx := context.Background()
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "end the hold whose row came back released")
	require.Zero(h.t, code, "hold abort of the hold restored released: %s", stderr)
	require.Equal(h.t, holdrecord.StateDone, latestState(h.journal(id), holdrecord.CommandAbort), "the abort wrote no done entry")
	cohort, err := h.s.Records.Records(ctx, id, "cohort")
	require.NoError(h.t, err)
	require.Empty(h.t, cohort, "the abort left the hold's cohort record")
	require.Equal(h.t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	code, _, stderr = h.run(actionSet, "--hold", id, "--reason", "a set after the end")
	require.NotZero(h.t, code, "a set was admitted after the abort ended the hold")
	require.Contains(h.t, stderr, id)
}

// `hold restore --hold` sends released first and held only when the route refuses released with
// bad_transition: the route's signed row log decides, not the journal's intent. A row lost while
// the hold was prepare, after `hold set`'s intent and before its move, comes back released with
// the hold's id, since the log's latest entry is the prepare row, and clients are admitted. `hold
// abort` then ends the hold: on a released row whose journal shows prepare the table admits it
// (holdrecord's Request.RowReleased), it deletes the cohort record, and its done entry ends the
// journal. The control is a restore by the journal: a hold set entry sends held, so the row comes
// back held, and hold set's rerun cannot move it from prepare.
func TestHoldARowLostAfterSetsIntentInPrepareIsRestoredReleased(t *testing.T) {
	h := newHeldStack(t)
	ctx := context.Background()
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	_, err := h.s.Records.PutRecord(ctx, id, "cohort", "cohort", 0, []byte(`{"boundary":1}`))
	require.NoError(t, err)
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandSet}, nil)
	require.NoError(t, err, "hold set's intent, with the row prepare")
	h.deleteRow()

	code, stdout, stderr := h.run(actionRestore, "--hold", id, "--reason", "lost after set's intent, before its move")
	require.Zero(t, code, "the restore of a row lost in prepare after set's intent: %s", stderr)
	row := h.row()
	require.Equal(t, natsgrant.OperatorPhaseReleased, row.Phase, "the route's log holds no held row of the hold")
	require.Equal(t, id, row.HoldID)
	require.Contains(t, stdout, "hold abort --hold "+id)
	require.True(t, h.listenerAdmitted(), "a writer was refused under the restored released row")
	h.requireAbortEndsTheReleasedHold(id)
}

// A hold that `hold abort` ended from prepare, after `hold set`'s intent, leaves no abort entry in
// its journal, and its row released with its hold id. Its row lost then comes back released, which
// the route stores after the abort's released entry, and clients are admitted. The control is a
// restore by the journal: the set entry sends held, which the route refuses after a released entry
// (bad_transition), so no row comes back and every client stays refused.
func TestHoldAHoldAbortedFromPrepareIsRestoredReleased(t *testing.T) {
	h := newHeldStack(t)
	ctx := context.Background()
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandSet}, nil)
	require.NoError(t, err, "hold set's intent, with the row prepare")
	code, stdout, stderr := h.run(actionAbort, "--hold", id, "--reason", "abort from prepare after set's intent")
	require.Zero(t, code, "the abort from prepare: %s", stderr)
	require.Contains(t, stdout, "from prepare")
	h.deleteRow()

	code, _, stderr = h.run(actionRestore, "--hold", id, "--reason", "the aborted hold's row is gone")
	require.Zero(t, code, "the restore of a hold aborted from prepare: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	require.True(t, h.listenerAdmitted(), "a writer was refused under the restored released row")
}

// A row lost in prepare before the hold's journal was written, since `hold prepare` moved the row
// and its journal write did not land, comes back released with the hold's id by `hold restore
// --hold`, and `hold abort` ends the hold on that row: with no journal to admit it, the abort writes
// no entry (holdrecord's ReleasedNoJournalAbort), and the row stays released. Where neither a journal
// nor a cohort record holds the id, the route refuses released with no hold id after the prepare
// entry, naming the hold, and the restore sends its id; the control is a restore that refuses such an
// id, which leaves every client but the operator refused. Where a cohort record is left, the restore
// names it and the abort deletes it; the control is an abort that leaves it in the database.
func TestHoldARowLostInPrepareBeforeItsJournalIsRestoredAndAborted(t *testing.T) {
	for _, row := range []struct {
		name   string
		cohort bool
		left   string
	}{
		{name: "neither record", left: "it has no journal and no cohort record"},
		{name: "a cohort record", cohort: true, left: "its cohort record is still in the broker's database"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHeldStack(t)
			ctx := context.Background()
			h.brokerFails(func(req *http.Request, _ []byte) bool {
				return req.Method == http.MethodPut && req.URL.Path == "/v1/nats-hold/records"
			})
			code, _, stderr := h.run(actionPrepare, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a prepare whose journal write fails")
			require.NotZero(t, code, "hold prepare whose journal write failed")
			id := h.row().HoldID
			require.Contains(t, stderr, "hold "+id+" is prepared, and its journal was not written")
			journaled, err := hasJournal(ctx, h.s.Records, id)
			require.NoError(t, err)
			require.False(t, journaled, "the hold has a journal")
			if row.cohort {
				_, err := h.s.Records.PutRecord(ctx, id, holdrecord.CohortKind, "cohort", 0, []byte(`{"boundary":1}`))
				require.NoError(t, err, "the hold's cohort record")
			}
			h.deleteRow()

			code, stdout, stderr := h.run(actionRestore, "--hold", id, "--reason", "lost in prepare before its journal")
			require.Zero(t, code, "the restore of a row lost in prepare before its journal: %s", stderr)
			restored := h.row()
			require.Equal(t, natsgrant.OperatorPhaseReleased, restored.Phase)
			require.Equal(t, id, restored.HoldID)
			require.Contains(t, stdout, row.left)
			require.Contains(t, stdout, "hold abort --hold "+id)
			require.True(t, h.listenerAdmitted(), "a writer was refused under the restored released row")

			code, stdout, stderr = h.run(actionAbort, "--hold", id, "--reason", "end the hold that never wrote a journal")
			require.Zero(t, code, "hold abort of the released row with no journal: %s", stderr)
			require.Contains(t, stdout, "no journal")
			require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
			journaled, err = hasJournal(ctx, h.s.Records, id)
			require.NoError(t, err)
			require.False(t, journaled, "the abort wrote a journal for a hold that had none")
			cohort, err := h.s.Records.Records(ctx, id, holdrecord.CohortKind)
			require.NoError(t, err)
			require.Empty(t, cohort, "the abort left the hold's cohort record")
			h.prepared(holdrecord.WorkflowBucketsRestore)
		})
	}
}
