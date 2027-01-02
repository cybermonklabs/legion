package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The architect closes its issue in Dispatch with its own login, and Dispatch closes it on its
// verified basis. The daemon asked for no close, so the close is not its own. The run ends there:
// the issue is done with the verification's time, nothing holds it stopped, and no status write is
// left to send.
func TestAVerifiedCloseByTheArchitectEndsTheRunWithNoStatusWriteLeft(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	for _, step := range []TriggerKind{TriggerImplementationReady, TriggerTesterPassed, TriggerReviewApproved, TriggerSignOff, TriggerRetroCompleted} {
		move(t, rig.pool, rig.engine, waitRoot, step, record.TaskPlace{}, record.PhaseRow{})
	}
	takeMergeIssue(t, rig.pool, rig.engine, waitRoot, waitRepo, waitRootNumber, waitRootMerge, headOne)
	issue := rig.issue(waitRoot)
	if issue.Phase != phase.Verifying {
		t.Fatalf("the issue stands in %s before the architect's close, want %s", issue.Phase, phase.Verifying)
	}
	verified := rig.now.Add(17 * time.Second).Truncate(time.Microsecond)
	mustTake(t, "the architect's verified close", rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: issue.LastDispatchSeq + 1,
		Type: "issue.closed", Status: record.DoneStatus, Title: issue.Title, Parent: derefParent(issue.Parent), Rank: issue.Rank,
		ResolvedRepo: issue.Repo, HandedOver: issue.HandedOver, ActorSession: "0193e1f2-7c4a-7d10-9b3e-5a2f8c6d4e01", VerifiedCloseAt: &verified}))
	closed := rig.issue(waitRoot)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.StoppedBy != "" ||
		closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(verified) {
		t.Fatalf("the architect's verified close left phase %s, status %q, stop %q and verification time %v; want done, no stop and %s",
			closed.Phase, closed.Status, closed.StoppedBy, closed.ClosedOnChecksAt, verified)
	}
	if writes := queuedStatusRows(t, rig.pool, waitRoot); len(writes) != 0 {
		t.Fatalf("the architect's verified close left the status writes %+v, want none", writes)
	}
}
