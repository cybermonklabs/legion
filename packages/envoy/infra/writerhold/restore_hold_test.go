package writerhold

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// `hold restore --hold <id>` of a mistyped id, one with neither a journal nor a cohort record that
// the log's latest entry does not name, never writes that id into the row, where it would send the
// operator to end a hold that is not there. After a released entry, which the broker would take
// under any id, the row comes back with no hold id and the output says so. After a prepare entry
// the restore is refused, naming the prepared hold, and writes nothing. The control is a restore
// that sends the id it was given: the row then carries the mistyped id.
func TestHoldRestoreOfAMistypedIdKeepsItOffTheRow(t *testing.T) {
	h := newHeldStack(t)
	mistyped := newHoldID()
	h.deleteRow()

	code, stdout, stderr := h.run(actionRestore, "--hold", mistyped, "--reason", "a mistyped hold id after a released entry")
	require.Zero(t, code, "restore of a mistyped id after a released entry: %s", stderr)
	require.Contains(t, stdout, "no hold of that id is left to end")
	require.NotContains(t, stdout, "hold abort")
	row := h.row()
	require.Equal(t, natsgrant.OperatorPhaseReleased, row.Phase)
	require.Empty(t, row.HoldID)

	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	h.deleteRow()
	code, stdout, stderr = h.run(actionRestore, "--hold", mistyped, "--reason", "a mistyped hold id after a prepare entry")
	require.Equal(t, 1, code, "restore of a mistyped id after a prepare entry: %s%s", stdout, stderr)
	require.Contains(t, stderr, "a prepare row of hold "+id)
	require.Contains(t, stderr, "hold restore --hold "+id)
	_, err := h.s.Records.Row(context.Background())
	require.Error(t, err, "the refused restore wrote a row")
}

// After an abort from prepare, which deleted the hold's cohort record and left its journal open, a
// row lost and restored with --hold comes back released with the hold's id, and the output says
// what is true: the cohort record is gone, and the journal is still open, which `hold abort` ends.
// The control is a restore that says the cohort record "is still in the broker's
// database".
func TestHoldRestoreAfterAnAbortFromPrepareSaysTheCohortIsGone(t *testing.T) {
	h := newHeldStack(t)
	ctx := context.Background()
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	_, err := h.s.Records.PutRecord(ctx, id, "cohort", "cohort", 0, []byte(`{"boundary":1}`))
	require.NoError(t, err)
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "abort from prepare")
	require.Zero(t, code, "the abort from prepare: %s", stderr)
	h.deleteRow()

	code, stdout, stderr := h.run(actionRestore, "--hold", id, "--reason", "the aborted hold's row is gone")
	require.Zero(t, code, "the restore: %s", stderr)
	require.NotContains(t, stdout, "cohort record is still")
	require.Contains(t, stdout, "no cohort record")
	require.Contains(t, stdout, "hold abort --hold "+id)
	h.requireAbortEndsTheReleasedHold(id)
}
