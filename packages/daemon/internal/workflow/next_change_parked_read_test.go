package workflow

import (
	"bytes"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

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
	if parked.Phase != phase.Done || parked.Status != "backlog" || parked.NextChange != changeGeneration || len(parked.CloseWait) == 0 {
		t.Fatalf("%s after a-person's backlog stands in %s with status %s, change %d open and the stored wait %s; want it parked at done with backlog, change %d open and a wait stored",
			waitRoot, parked.Phase, parked.Status, parked.NextChange, parked.CloseWait, changeGeneration)
	}

	rig.now = rig.now.Add(time.Minute)
	rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Failure: "Dispatch answered 503"})

	got := rig.issue(waitRoot)
	if got.Phase != phase.Done || got.Status != "backlog" || got.NextChange != changeGeneration {
		t.Fatalf("%s after the failed read stands in %s with status %s and change %d open, want the park at done with backlog and change %d",
			waitRoot, got.Phase, got.Status, got.NextChange, changeGeneration)
	}
	if !bytes.Equal(got.CloseWait, parked.CloseWait) {
		t.Fatalf("the stored wait of %s after the failed read = %s, want it as the park left it: %s", waitRoot, got.CloseWait, parked.CloseWait)
	}
}
