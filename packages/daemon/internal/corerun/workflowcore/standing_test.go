package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAMoveWritesTheStatusOfThePhaseItEnters(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
	r.carry("pass", func(s *workflow.State) { s.Tasks[0].At = 4 })
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'reviewing' and status = 'in_progress'`, issueKey); n != 1 {
		t.Errorf("issues in reviewing with the status in_progress = %d, want 1: only the issue architect uses needs_review (R47)", n)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'dispatch_status'`, issueKey); n != 0 {
		t.Errorf("queued Dispatch status writes = %d, want none: Dispatch alone commits issue status (R47)", n)
	}
}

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
