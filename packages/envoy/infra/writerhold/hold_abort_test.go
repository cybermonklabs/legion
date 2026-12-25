package writerhold

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// journal reads hold id's journal.
func (h *heldStack) journal(id string) holdrecord.Done {
	h.t.Helper()
	d, _, err := h.s.Records.Journal(context.Background(), id)
	require.NoError(h.t, err)
	return d
}

// hubRestoreHold sets a hub-restore hold through `hold set --workflow hub-restore`, which reads every
// claim's disk into the journal's step-1 map before the row turns held, and returns its id.
func (h *heldStack) hubRestoreHold() string {
	h.t.Helper()
	h.awaitStreamLeaders()
	code, stdout, _ := h.run(actionSet, "--workflow", string(holdrecord.WorkflowHubRestore), "--reason", "a hub restore")
	require.Zero(h.t, code, "hold set --workflow hub-restore")
	row := h.row()
	require.Equal(h.t, natsgrant.OperatorPhaseHeld, row.Phase)
	require.Contains(h.t, stdout, row.HoldID)
	step1, ok := holdrecord.Step1(h.journal(row.HoldID))
	require.True(h.t, ok, "hold set wrote no step-1 map")
	for i := range h.s.Cluster.Servers {
		require.NotEmpty(h.t, step1["step1_disk_id."+holdtest.Claim(i)], "the step-1 map lacks %s", holdtest.Claim(i))
	}
	return row.HoldID
}

// TestHoldAbortBeforeAnyProve shows hold abort where nothing was restored. From prepare it deletes
// the hold's cohort record, then moves the row to released; a held row is refused in every workflow
// but hub-restore. In hub-restore it is admitted and final before any done prove, with every claim
// still on its step-1 disk id, and releases the hold.
func TestHoldAbortBeforeAnyProve(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()

	// From prepare: the cohort record goes, then the row.
	id := h.prepared(holdrecord.WorkflowCutover)
	_, err := h.s.Records.PutRecord(ctx, id, "cohort", "cohort", 0, []byte(`{"boundary":1}`))
	require.NoError(t, err)
	code, _, _ := h.run(actionAbort, "--hold", id, "--reason", "abort from prepare")
	require.Zero(t, code)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	cohort, err := h.s.Records.Records(ctx, id, "cohort")
	require.NoError(t, err)
	require.Empty(t, cohort, "abort left the cohort record")

	// A held row outside hub-restore where no command has stopped is refused: abort is the way out
	// of a failed command, not a way to end a workflow that is going well.
	id = h.prepared(holdrecord.WorkflowBucketsRestore)
	h.heldWithoutTheSteps(id)
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "abort a held buckets hold")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "no command has stopped")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.NoError(t, abortHeldForTest(ctx, h, id))

	// In hub-restore, before any prove, on every step-1 disk: admitted, final, released.
	id = h.hubRestoreHold()
	code, _, _ = h.run(actionAbort, "--hold", id, "--reason", "nothing was restored")
	require.Zero(t, code)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	d := h.journal(id)
	require.Equal(t, "done", latestState(d, holdrecord.CommandAbort))
	require.True(t, d.Complete, "abort's done entry did not complete the record")
}

// TestHoldAbortOverARestoredDisk shows hold abort refused at its disk check once a restore has
// landed, writing a stop entry, after which a prove of the restored claim is admitted, and the abort
// after it on its own stop. Control: a fresh reading at abort's start, in place of the step-1 map,
// passes the restored disk. It fails when abort releases over a restored disk, or leaves the hold
// with no way out.
func TestHoldAbortOverARestoredDisk(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()

	// A restore lands on claim 0: abort is refused at its disk check, with a stop entry, and a
	// prove of the restored claim is then admitted and done. After the done prove, abort is admitted
	// on its own stop (holdrecord's AbortAfterOwnStop), and its disk check compares each claim with
	// the disk the done prove recorded, not step 1's, so it releases over the proven disk. The
	// control is the check against step 1's disks, which refused claim 0 here.
	id := h.hubRestoreHold()
	h.disks.Remake(0)
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "abort over a restore")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, holdtest.Claim(0))
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase, "abort released over a restored disk")
	require.Equal(t, "stop", latestState(h.journal(id), holdrecord.CommandAbort), "the refused abort wrote no stop entry")
	// The control: a reading made afresh at abort's start holds the restored disk, so an
	// abort that compared with such a reading, in place of the step-1 map, would have released over
	// the restore. Step 1's map, which abort compares with, names claim 0's disk before the restore.
	step1, ok := holdrecord.Step1(h.journal(id))
	require.True(t, ok)
	fresh, _, err := readDisks(ctx, h.op)
	require.NoError(t, err)
	recorded := map[string]string{}
	for i := range h.s.Cluster.Servers {
		recorded[holdtest.Claim(i)] = step1["step1_disk_id."+holdtest.Claim(i)]
	}
	requireRefusal(t, sameDisks(StepPreflight, "step 1's disk", recorded, fresh), StepPreflight, holdtest.Claim(0))
	code, _, _ = h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
	require.Zero(t, code, "the prove after the refused abort")
	require.Equal(t, "done", latestState(h.journal(id), holdrecord.CommandProve))
	code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "abort after a done prove")
	require.Zero(t, code, "abort after a done prove, on its own stop, over the proven disk: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	require.True(t, h.journal(id).Complete, "abort's done entry did not complete the record")
}

// TestHoldAbortAfterADoneProveWithNoStop shows hold abort refused ErrExcluded once a prove is done
// and no abort of the hold has stopped.
func TestHoldAbortAfterADoneProveWithNoStop(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()

	// After a done prove, an abort with no stop entry is refused ErrExcluded.
	id := h.hubRestoreHold()
	h.disks.Remake(1)
	code, _, _ := h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(1)+"="+holdtest.Name(1))
	require.Zero(t, code, "the prove of a restored claim")
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "abort after a done prove, with no stop")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, holdrecord.ErrExcluded.Error())
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
}

// TestHoldAbortKilledAroundItsMove shows that an abort killed before its row move reruns and
// releases, and that one killed after the move leaves the row released, so the next hold is
// prepared. Controls: an abort intent with no stop entry leaves every other command refused
// ErrBusy; and an abort that writes its done entry before its move leaves a complete record over a
// held row whose rerun is refused ErrAlreadyDone.
func TestHoldAbortKilledAroundItsMove(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()

	// The control of the stop entry: an abort intent with no stop leaves every command ErrBusy.
	id := h.hubRestoreHold()
	_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandAbort}, nil)
	require.NoError(t, err)
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandProve, DisksMoved: true}, nil)
	require.ErrorIs(t, err, holdrecord.ErrBusy, "the control: a prove was admitted over abort's pending intent")
	// That intent is an abort killed before its row move: its rerun is admitted, rechecks the disks
	// (all on step 1's) and releases.
	code, _, _ := h.run(actionAbort, "--hold", id, "--reason", "the rerun of a killed abort")
	require.Zero(t, code, "the rerun of an abort killed before its move")
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)

	// An abort killed after its move and before its done entry: the row is released, and the next
	// hold is prepared at once.
	id = h.hubRestoreHold()
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandAbort}, nil)
	require.NoError(t, err)
	_, err = h.s.Records.MoveRow(ctx, h.row().Gen, natsgrant.OperatorPhaseReleased, id, "abort's move, then its crash")
	require.NoError(t, err)
	next := h.prepared(holdrecord.WorkflowBucketsRestore)
	require.NotEqual(t, id, next)
	code, _, _ = h.run(actionAbort, "--hold", next, "--reason", "end the next hold")
	require.Zero(t, code)

	// The control: an abort that writes its done entry before its move, killed between the two,
	// leaves a complete record over a held row, and the rerun is refused ErrAlreadyDone.
	id = h.hubRestoreHold()
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandAbort}, nil)
	require.NoError(t, err)
	require.NoError(t, h.s.Records.AppendDone(ctx, id, holdrecord.CommandAbort, nil))
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "the rerun after a done entry written before the move")
	require.Equal(t, 1, code, "the control")
	require.Contains(t, stderr, holdrecord.ErrAlreadyDone.Error())
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
}

// A proven disk that is gone: after a restore onto claim 0, an abort's stop
// and a done prove of the restored disk, that disk is made again under its name, so the name now
// has another numeric id than the prove recorded. The abort, admitted on its own stop, reads the
// proven disk by its name, finds it gone, and is refused naming it, with a stop, and the row stays
// held. The operator restores onto another disk (here the made-again one) and proves it; the abort
// after that prove, admitted on its own stop, reads the newest done prove and releases. The control
// is the check against step 1's disks, which refused claim 0 without naming the proven disk gone,
// so the operator was told to restore onto a disk the hub no longer has.
func TestHoldAbortAfterTheProvenDiskIsGone(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	id := h.hubRestoreHold()
	h.disks.Remake(0)
	code, _, _ := h.run(actionAbort, "--hold", id, "--reason", "abort over a restore")
	require.Equal(t, 1, code)
	restored := holdtest.Claim(0) + "=" + holdtest.Name(0)
	code, _, _ = h.run(actionProve, "--hold", id, "--restored", restored)
	require.Zero(t, code, "the prove of the restored disk")

	h.disks.Remake(0)
	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "the proven disk is gone")
	require.Equal(t, 1, code, "an abort whose proven disk is gone")
	require.Contains(t, stderr, "the done prove's disk of "+holdtest.Claim(0)+" is gone")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase, "an abort released over a gone proven disk")
	require.Equal(t, "stop", latestState(h.journal(id), holdrecord.CommandAbort), "the refusal wrote no stop naming the gone disk")

	code, _, stderr = h.run(actionProve, "--hold", id, "--restored", restored)
	require.Zero(t, code, "the prove of the disk restored onto after the gone-disk stop: %s", stderr)
	code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "abort over the new epoch's disk")
	require.Zero(t, code, "the abort after the new prove: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	require.True(t, h.journal(id).Complete)
}

// An abort killed after its row move and before its done entry leaves the row released under its
// hold id and its intent pending, so the record is not complete and the end rule cannot apply: a
// later `hold restore --hold` of that id would put an aborted hold back to held. Its rerun sends
// no move and writes the done entry, which completes the record. The control is a rerun that
// prints "already released" and writes nothing, leaving the record incomplete.
func TestHoldAnAbortKilledBeforeItsDoneEntry(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	id := h.hubRestoreHold()
	_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandAbort}, nil)
	require.NoError(t, err)
	_, err = h.s.Records.MoveRow(ctx, h.row().Gen, natsgrant.OperatorPhaseReleased, id, "abort's move, then its crash")
	require.NoError(t, err)
	require.False(t, h.journal(id).Complete, "the killed abort completed the record")
	gen := h.row().Gen

	code, stdout, _ := h.run(actionAbort, "--hold", id, "--reason", "the rerun of an abort killed after its move")
	require.Zero(t, code)
	require.Contains(t, stdout, "done entry is now written")
	require.Equal(t, gen, h.row().Gen, "the rerun moved the row again")
	d := h.journal(id)
	require.Equal(t, "done", latestState(d, holdrecord.CommandAbort))
	require.True(t, d.Complete, "the rerun left the aborted hold's record incomplete")
}
