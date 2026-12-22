package workflow

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A read of a stopped next change's checks that fails leaves the change's stored wait as the stop
// left it (R36 of dispatch://INFRA-3570/spec, as R2 keeps a park): a person's backlog stops the
// change where it stands, in implementing, the change still named open, and no judge reads its
// checks while the stop lasts (checksJudged, worksOpenChange). Before the stop a counted read of
// the change's generation stands, so a failed read of a change the close judges would keep that
// read's terms in the stored wait (keepFailedRead). The fault it catches is the failed-read capture
// written into a stopped change's wait (its control: keepsFailure read as a verifying issue or one
// on its next change, record.OnNextChange, which writes a Failed capture over the stop).
func TestAParkedChangeKeepsItsStoredWaitThroughAFailedRead(t *testing.T) {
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
	parked := rig.issue(waitRoot)
	if parked.Phase != phase.Implementing || parked.DispatchStatus != "backlog" || parked.BacklogAt == nil || parked.NextChange != changeGeneration || len(parked.CloseWait) == 0 {
		t.Fatalf("%s after a-person's backlog stands in %s with Dispatch status %s, backlog stop at %v, change %d open and the stored wait %s; want it stopped in implementing with backlog, change %d open and a wait stored",
			waitRoot, parked.Phase, parked.DispatchStatus, parked.BacklogAt, parked.NextChange, parked.CloseWait, changeGeneration)
	}

	rig.now = rig.now.Add(time.Minute)
	rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Failure: "Dispatch answered 503"})

	got := rig.issue(waitRoot)
	if got.Phase != phase.Implementing || got.DispatchStatus != "backlog" || got.NextChange != changeGeneration {
		t.Fatalf("%s after the failed read stands in %s with Dispatch status %s and change %d open, want the stop in implementing with backlog and change %d",
			waitRoot, got.Phase, got.DispatchStatus, got.NextChange, changeGeneration)
	}
	if !bytes.Equal(got.CloseWait, parked.CloseWait) {
		t.Fatalf("the stored wait of %s after the failed read = %s, want it as the park left it: %s", waitRoot, got.CloseWait, parked.CloseWait)
	}
}
