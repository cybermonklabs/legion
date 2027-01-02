package workflowcore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestARowReadAsTheRowOfNoStepIsWrittenBackThere(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer"})
	})
	r.carry("review", func(s *workflow.State) {
		s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: "legion-legion-legion-208-reviewer",
			Commit: "h4", Record: "rec-review", Version: 1, Completed: ms(epoch)})
	})
	if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'reviewer' and step_task = '' and step_place = 0 and handoff_record = 'rec-review'`, issueKey); n != 1 {
		t.Errorf("reviewer rows of no step holding the review = %d, want 1", n)
	}
	if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'reviewer' and step_task = 'default'`, issueKey); n != 0 {
		t.Errorf("reviewer rows of the step = %d, want none: the row of no step stands for it", n)
	}
}

func TestLoaderSortsAndDeduplicatesPhaseRows(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range []record.PhaseRow{
			{Issue: issueKey, Role: claim.RoleReviewer, StepTask: "default", StepPlace: 4, HandoffCommit: "review"},
			{Issue: issueKey, Role: claim.RoleTester, StepTask: "default", StepPlace: 3, HandoffCommit: "test"},
			{Issue: issueKey, Role: claim.RoleImplementer, StepTask: "default", StepPlace: 2, HandoffCommit: "implement"},
			{Issue: issueKey, Role: claim.RolePlanner, StepTask: "default", StepPlace: 1, HandoffCommit: "plan"},
		} {
			if err := record.NewStore().PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	})
	if _, err := r.pool.Exec(t.Context(), `insert into phases select * from phases
		where issue = $1 and role = 'tester' and source = row('default', 3)::retained_phase_source`, issueKey); err == nil ||
		!strings.Contains(err.Error(), "23505") {
		t.Fatalf("duplicating the tester's source row = %v, want primary-key refusal 23505", err)
	}

	var source []int
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.StepTask == "default" && row.StepPlace > 0 && row.StepPlace <= 4 {
				source = append(source, row.StepPlace)
			}
		}
		return nil
	})
	if len(source) != 4 || source[0] != 2 || source[1] != 1 || source[2] != 4 || source[3] != 3 {
		t.Fatalf("source rows by role = %v; want [2 1 4 3], so the loader must reorder them", source)
	}
	got := r.load(workflow.Event{}).Rows
	seen := make(map[int64]bool)
	for i, row := range got {
		if i > 0 {
			prev := got[i-1]
			if prev.Task > row.Task || prev.Task == row.Task && (prev.Place > row.Place ||
				prev.Place == row.Place && prev.Role >= row.Role) {
				t.Fatalf("rows are not strictly ordered by task, place and role: %+v", got)
			}
		}
		if row.Task == "default" && row.Place >= 1 && row.Place <= 4 {
			seen[row.Place] = true
		}
	}
	if len(seen) != 4 {
		t.Fatalf("loaded rows cover %d of the four source places: %+v", len(seen), got)
	}
}

func TestATaskTheStepStartsGetsItsBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'waiting', branch = '', running_kind = '', progress.position = 0 where issue = $1`, issueKey)
		return err
	})
	r.carry("start", func(s *workflow.State) {
		s.Tasks[0].State, s.Tasks[0].At = workflow.TaskRunning, 1
	})
	if n := r.count(`select count(*) from retained_tasks where issue = $1 and task = 'default' and branch = $2
		and state = 'running' and running_kind = 'step' and position = 1 and step_wait = ''`, issueKey, claim.IssueBranch(issueKey)); n != 1 {
		t.Fatalf("running tasks at step 1 on the issue's own branch without a wait = %d, want 1", n)
	}
}
