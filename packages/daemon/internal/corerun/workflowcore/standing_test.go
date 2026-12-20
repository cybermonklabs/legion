package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A move into another phase writes the issue there with that phase's Dispatch status and queues
// the status's write, as a move of the engine wrote it: a tester's pass into reviewing reads
// needs_review.
func TestAMoveWritesTheStatusOfThePhaseItEnters(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.carry("pass", func(s *workflow.State) { s.Tasks[0].At = 4 })
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'reviewing' and status = 'needs_review'`, issueKey); n != 1 {
		t.Errorf("issues in reviewing with the status needs_review = %d, want 1", n)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload::text like '%needs_review%'`, issueKey); n != 1 {
		t.Errorf("queued Dispatch status writes of needs_review = %d, want 1", n)
	}
}

// A move's phase-finished notice reaches the outbox after the next worker's start, which comes after
// the end of the run the move left, as the engine queued the three.
func TestAMovesNoticeFollowsItsStart(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	ended := r.count(`select coalesce(min(id), 0) from outbox where issue = $1 and kind = 'step_record' and payload->>'result' = 'passed'`, issueKey)
	started := r.count(`select coalesce(min(id), 0) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issueKey)
	noticed := r.count(`select coalesce(min(id), 0) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'phase-finished'`, issueKey)
	if ended == 0 || started == 0 || noticed == 0 || ended > started || started > noticed {
		t.Fatalf("the planner's end is outbox row %d, the implementer's start row %d and the phase-finished notice row %d, want them in that order",
			ended, started, noticed)
	}
}
