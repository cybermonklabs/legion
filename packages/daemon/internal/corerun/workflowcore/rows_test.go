package workflowcore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARowReadAsTheRowOfNoStepIsWrittenBackThere(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer"})
	})
	r.carry("review", func(s *workflow.State) {
		s.Rows = append(s.Rows, workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: "legion-legion-legion-208-reviewer",
			Commit: "h4", Record: "rec-review", Version: 1, Completed: ms(epoch)})
	})
	if n := r.count(`select count(*) from phases where issue = $1 and role = 'reviewer' and step_task = '' and step_place = 0 and handoff_record = 'rec-review'`, issueKey); n != 1 {
		t.Errorf("reviewer rows of no step holding the review = %d, want 1", n)
	}
	if n := r.count(`select count(*) from phases where issue = $1 and role = 'reviewer' and step_task = 'default'`, issueKey); n != 0 {
		t.Errorf("reviewer rows of the step = %d, want none: the row of no step stands for it", n)
	}
}

func TestLoaderSortsAndDeduplicatesPhaseRows(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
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
		where issue = $1 and role = 'tester' and step_task = 'default' and step_place = 3`, issueKey); err == nil ||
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

// The first task took the issue branch. Starting its dependent gives the latter its own
// branch before queuing the join.
func TestATaskTheStepStartsGetsItsBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false,
			contractTask{id: "input", roles: []string{"implementer"}},
			contractTask{id: "default", needs: []string{"input"}, roles: []string{"planner", "implementer"}}); err != nil {
			return err
		}
		return standTask(ctx, tx, "input", contractStep(1), record.TaskDone)
	})
	r.carry("start", func(s *workflow.State) {
		for i, task := range s.Tasks {
			if task.ID == "default" {
				s.Tasks[i].At, s.Tasks[i].State, s.Tasks[i].Wait, s.Tasks[i].JoinAttempt = 1, workflow.TaskRunning, workflow.WaitJoin, 1
			}
		}
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "planner", Place: 1, Phase: workflow.Planning}})
	branch := claim.TaskBranchOfGive(issueKey, "default", 1)
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and task = 'default' and branch = $2`, issueKey, branch); n != 1 {
		t.Fatalf("dependent tasks on branch %s = %d, want 1", branch, n)
	}
}
