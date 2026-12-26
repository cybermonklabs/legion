package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The close on an issue's checks stamps, in its stored wait, the sequence of the last Dispatch
// event the record had applied when that close committed. Everything that reads a move past the
// close rests on that one number: record.backInItsWork answers false without it, so a child the
// daemon closed reads as closed whatever reaches it afterwards, and no other test reads it.
func TestTheCloseOnItsChecksStampsTheSequenceTheRecordHadApplied(t *testing.T) {
	t.Parallel()
	const applied = 7
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")

	// A sequence of its own: the seed's own 1, and an unstamped 0, are both read as a failure.
	stands := rig.issue(waitRoot)
	stands.LastDispatchSeq = applied
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(t.Context(), tx, record.NewStore(), stands)
	})
	if got := rig.issue(waitRoot).LastDispatchSeq; got != applied {
		t.Fatalf("%s stands at sequence %d before its close, want %d: the close must have a sequence of its own to stamp, or this test proves nothing",
			waitRoot, got, applied)
	}

	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckRecorded)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	closed := rig.issue(waitRoot)
	if closed.Phase != phase.Done || closed.ClosedOnChecksAt == nil {
		t.Fatalf("%s stands at %s closed on its checks at %v, want done with that mark: the checks' pass must have closed it, or this test proves nothing",
			waitRoot, closed.Phase, closed.ClosedOnChecksAt)
	}
	stored := rig.stored(waitRoot)
	t.Logf("MEASURED the close on the checks of %s: applied sequence %d, closed at sequence %d, person moved at sequence %d",
		waitRoot, closed.LastDispatchSeq, stored.ClosedAtSeq, stored.PersonMovedAtSeq)
	if stored.ClosedAtSeq != applied {
		t.Errorf("the close of %s stamped the sequence %d, want %d, the sequence the record had applied: a move past the close is read against this number",
			waitRoot, stored.ClosedAtSeq, applied)
	}
	if stored.PersonMovedAtSeq != 0 {
		t.Errorf("the close of %s stamped a move past itself at sequence %d, want none: nothing had moved it when it closed",
			waitRoot, stored.PersonMovedAtSeq)
	}
}
