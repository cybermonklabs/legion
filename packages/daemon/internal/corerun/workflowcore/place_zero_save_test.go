package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A core row at place 0 — a run whose place a plan version left off its task's line (the loader's
// runOf, load.go) — is written only to its own (task, 0, role) row, never to the role's row of no
// step. That no-step row stands for every step of the role on a planned task that has no own row
// (load.go rows, record.StepRowOf), and a re-admission's fold leaves one standing
// (record/store_generation.go). The loader reads no place-0 row (rowAt), so the own row the fix
// writes is never read, while the no-step row it would have overwritten is. A report at a step
// place (place above 0) still writes onto the no-step row, which stands for that step.
func TestSaveRowsKeepsThePlaceZeroReportOffTheRowOfNoStep(t *testing.T) {
	t.Parallel()
	t.Run("a place-0 row leaves the role's row of no step alone", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Merging, nil)
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleMerger,
				Claim: "legion-legion-legion-208-merger", HandoffCommit: "nostep-commit", Summary: "earlier",
				CompletedAt: epoch.Add(-time.Minute)})
		})
		r.carry("place-zero", func(s *workflow.State) {
			s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 0, Role: "merger", Claim: "legion-legion-legion-208-merger",
				Commit: "head-t", Summary: "merged", Record: "rec-t", Version: 1, Completed: ms(epoch)})
		})
		if n := r.count(`select count(*) from phases where issue = $1 and role = 'merger' and step_task = '' and step_place = 0 and handoff_commit = 'nostep-commit'`, issueKey); n != 1 {
			t.Errorf("merger rows of no step holding their earlier commit = %d, want 1 unchanged: a place-0 report is no report of the no-step row", n)
		}
		if n := r.count(`select count(*) from phases where issue = $1 and role = 'merger' and step_task = '' and step_place = 0 and handoff_commit = 'head-t'`, issueKey); n != 0 {
			t.Errorf("merger no-step rows overwritten by the place-0 report = %d, want none", n)
		}
		if n := r.count(`select count(*) from phases where issue = $1 and role = 'merger' and step_task = 'default' and step_place = 0 and handoff_commit = 'head-t'`, issueKey); n != 1 {
			t.Errorf("the place-0 report's own (default, 0, merger) row = %d, want 1", n)
		}
	})
	t.Run("a step-place row still writes onto the row of no step", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Reviewing, nil)
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer,
				Claim: "legion-legion-legion-208-reviewer"})
		})
		r.carry("review", func(s *workflow.State) {
			s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: "legion-legion-legion-208-reviewer",
				Commit: "h4", Record: "rec-review", Version: 1, Completed: ms(epoch)})
		})
		if n := r.count(`select count(*) from phases where issue = $1 and role = 'reviewer' and step_task = '' and step_place = 0 and handoff_record = 'rec-review'`, issueKey); n != 1 {
			t.Errorf("reviewer rows of no step holding the review = %d, want 1: a step-place report writes onto the no-step row", n)
		}
		if n := r.count(`select count(*) from phases where issue = $1 and role = 'reviewer' and step_task = 'default'`, issueKey); n != 0 {
			t.Errorf("reviewer rows of the step = %d, want none: the row of no step stands for it", n)
		}
	})
}
