package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestSaveRowsKeepsThePlaceZeroReportOffTheRowOfNoStep(t *testing.T) {
	t.Parallel()
	t.Run("a place-0 row leaves the role's row of no step alone", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Merging)
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleMerger,
				Claim: "legion-legion-legion-208-merger", HandoffCommit: "nostep-commit", Summary: "earlier",
				CompletedAt: epoch.Add(-time.Minute)})
		})
		r.carry("place-zero", func(s *workflow.State) {
			s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 0, Role: "merger", Claim: "legion-legion-legion-208-merger",
				Commit: "head-t", Summary: "merged", Record: "rec-t", Version: 1, Completed: ms(epoch)})
		})
		if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'merger' and step_task = '' and step_place = 0 and handoff_commit = 'nostep-commit'`, issueKey); n != 1 {
			t.Errorf("merger rows of no step holding their earlier commit = %d, want 1 unchanged: a place-0 report is no report of the no-step row", n)
		}
		if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'merger' and step_task = '' and step_place = 0 and handoff_commit = 'head-t'`, issueKey); n != 0 {
			t.Errorf("merger no-step rows overwritten by the place-0 report = %d, want none", n)
		}
		if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'merger' and step_task = 'default' and step_place = 0 and handoff_commit = 'head-t'`, issueKey); n != 1 {
			t.Errorf("the place-0 report's own (default, 0, merger) row = %d, want 1", n)
		}
	})
	t.Run("a step-place row still writes onto the row of no step", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Reviewing)
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer,
				Claim: "legion-legion-legion-208-reviewer"})
		})
		r.carry("review", func(s *workflow.State) {
			s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: "legion-legion-legion-208-reviewer",
				Commit: "h4", Record: "rec-review", Version: 1, Completed: ms(epoch)})
		})
		if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'reviewer' and step_task = '' and step_place = 0 and handoff_record = 'rec-review'`, issueKey); n != 1 {
			t.Errorf("reviewer rows of no step holding the review = %d, want 1: a step-place report writes onto the no-step row", n)
		}
		if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'reviewer' and step_task = 'default'`, issueKey); n != 0 {
			t.Errorf("reviewer rows of the step = %d, want none: the row of no step stands for it", n)
		}
	})
}
