package workflow

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A read of a next change's checks that fails, while its issue is in backlog, leaves the change's stored wait as the move to backlog
// left it (R2): a person's move to backlog leaves the change in implementing at done, the change still named
// open, and no judge reads its checks (checksJudged). Before the move to backlog a counted read of the change's
// generation stands, so a failed read of a change the close judges would keep that read's terms in
// the stored wait (keepFailedRead). The fault it catches is the failed-read capture written into a
// backlogged change's wait (its control: keepsFailure read as a verifying issue or one on its next
// change, record.OnNextChange, which writes a Failed capture over the wait the move to backlog left).
func TestABacklogChangeKeepsItsStoredWaitThroughAFailedRead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	changeInImplementing(t, rig)
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.NextChange != changeGeneration {
		t.Fatalf("%s after the change's counted read stands in %s with change %d open, want change %d open in implementing",
			waitRoot, got.Phase, got.NextChange, changeGeneration)
	}

	open := rig.issue(waitRoot)
	rig.observe(intake.DispatchIssue{Key: waitRoot, Seq: open.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog", Title: open.Title,
		Rank: open.Rank, ResolvedRepo: waitRepo, ClaimKnown: true, PersonActor: "a-person"})
	movedToBacklog := rig.issue(waitRoot)
	if movedToBacklog.Phase != phase.Done || movedToBacklog.Status != "backlog" || movedToBacklog.NextChange != changeGeneration || len(movedToBacklog.CloseWait) == 0 {
		t.Fatalf("%s after a-person's backlog stands in %s with status %s, change %d open and the stored wait %s; want it at done with backlog, change %d open and a wait stored",
			waitRoot, movedToBacklog.Phase, movedToBacklog.Status, movedToBacklog.NextChange, movedToBacklog.CloseWait, changeGeneration)
	}

	rig.now = rig.now.Add(time.Minute)
	rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Failure: "Dispatch answered 503"})

	got := rig.issue(waitRoot)
	if got.Phase != phase.Done || got.Status != "backlog" || got.NextChange != changeGeneration {
		t.Fatalf("%s after the failed read stands in %s with status %s and change %d open, want it still at done with backlog and change %d",
			waitRoot, got.Phase, got.Status, got.NextChange, changeGeneration)
	}
	if !bytes.Equal(got.CloseWait, movedToBacklog.CloseWait) {
		t.Fatalf("the stored wait of %s after the failed read = %s, want it as the move to backlog left it: %s", waitRoot, got.CloseWait, movedToBacklog.CloseWait)
	}
}
