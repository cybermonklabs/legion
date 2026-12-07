package admit

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The first stall arm reads the architect's own task of the entry its row names, and a task of
// another role on the architect's claim, the implementer's of the owner's retro, is none of it
// however alike its entry reads: the arm answers nothing of it and reads nothing more.
func TestTheFirstStallArmReadsNoTaskOfAnotherRole(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	queued := now.Add(-2 * workflow.StrandedReleaseWake)
	root := record.Issue{Key: "LEGION-803", Tree: "LEGION-803", Phase: phase.Retro, Generation: 7}
	run := record.RoleRun{Claim: &record.RoleClaim{Role: claim.RoleArchitect, State: supervise.StateIdle, LastReady: queued,
		GivenEntry: 1, Pending: &supervise.Delivery{ID: "outbox:5", Task: "the retro", Generation: 7, Entry: 1, Phase: phase.Retro,
			Role: claim.RoleImplementer, QueuedAt: queued}}}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("the arm read on past the implementer's task of entry 1 as the architect's (%v), want it to answer nothing of it", r)
		}
	}()
	said, err := (&Admission{}).architectTookNothing(context.Background(), nil, root, record.PhaseEntry{Entry: 1}, run, stallFloor{}, now)
	if err != nil || said != "" {
		t.Fatalf("the arm answers %q, %v over the implementer's task of entry 1, want nothing: it is no task of the architect's entry", said, err)
	}
}
