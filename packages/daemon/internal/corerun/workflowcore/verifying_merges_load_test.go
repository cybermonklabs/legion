package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// storedStanding is what a case reads back of the rows it wrote before the load: the issue's own
// state (record.Issue.OwnState), the phase its copy names, and each plan task's state and place
// at the issue's generation by task id, nil for a generation with no plan rows.
type storedStanding struct {
	own    record.IssueState
	copied phase.Phase
	tasks  map[string]string
}

func readStanding(r *rig) storedStanding {
	r.t.Helper()
	var read storedStanding
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		read.own, read.copied = issue.OwnState, issue.Phase
		stored, err := records.Plan(ctx, tx, issueKey, issue.Generation)
		if err != nil || stored == nil {
			return err
		}
		read.tasks = map[string]string{}
		for _, task := range stored.Tasks {
			read.tasks[task.Task] = string(task.State) + " at " + placeName(task.Place)
		}
		return nil
	})
	return read
}

// The loader reads a done task as verifying only where its issue's own state is verifying and the
// task's line holds the merge (line.state, its record.TaskDone case), so a write that makes a task
// verifying keeps it a task that merges: the Go backing of the Lean copy's EngineWrite.engineMove.
//   - A plan: task a, whose line is its two steps, and task m, which needs a, so m is the plan's
//     merging task and its line ends in the merge, on the line of the release before (the retro,
//     then the merge) and on an attesting run (the merge beside the retro). Main's engine stood a
//     done past its last step and m done at its merge, then the close's wait moved the issue into
//     verifying (recordtest.SeedAt). m loads verifying, and a, done on the same verifying issue,
//     loads done.
//   - No plan rows: the issue's one task "" walks today's line (record.TodaysSteps on phase.Order),
//     which ends in the retro and the merge, and the loader reads it verifying from the issue's own
//     state alone. The issue is seeded in verifying on the default plan and its plan rows deleted,
//     as a run with no plan rows stands (TestAnIssueWithNoPlanRowsIsItsOneTask). The task stands at
//     place 0: its place is the place of the issue's copy's phase on today's line (line.at), and
//     verifying is none of them.
//
// Each case first reads its rows back, so a load of other rows proves nothing.
func TestAVerifyingIssueLoadsVerifyingOnlyTheTaskThatMerges(t *testing.T) {
	t.Parallel()
	impl, review := workflow.Implementing, workflow.Reviewing
	pair := []string{"implementer", "reviewer"}
	stepsLine := []workflow.Phase{impl, review}
	for _, tc := range []struct {
		name    string
		attests bool
		mLine   []workflow.Phase
	}{
		{name: "a plan on the line of the release before", mLine: []workflow.Phase{impl, review, workflow.Retro, workflow.Merging}},
		{name: "a plan with its merge beside the retro", attests: true, mLine: []workflow.Phase{impl, review, workflow.Merging}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, tc.attests, contractTask{id: "a", roles: pair},
					contractTask{id: "m", needs: []string{"a"}, roles: pair}); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "m", contractMerge, record.TaskDone); err != nil {
					return err
				}
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Verifying)
				return err
			})
			want := storedStanding{own: record.IssueVerifying, copied: phase.Verifying, tasks: map[string]string{
				"a": string(record.TaskDone) + " at " + placeName(contractStep(2)),
				"m": string(record.TaskDone) + " at " + placeName(contractMerge)}}
			if got := readStanding(r); !reflect.DeepEqual(got, want) {
				t.Fatalf("the case stored %+v, want %+v: this case proves nothing", got, want)
			}
			s := r.load(workflow.Event{})
			a, m := taskByID(t, s, "a"), taskByID(t, s, "m")
			if got := linePhases(a); !reflect.DeepEqual(got, stepsLine) || a.At != int64(len(stepsLine)) {
				t.Fatalf("task a loads the line %v at place %d, want %v at its last step: this case proves nothing", got, a.At, stepsLine)
			}
			if got := linePhases(m); !reflect.DeepEqual(got, tc.mLine) || m.At != int64(len(tc.mLine)) {
				t.Fatalf("task m loads the line %v at place %d, want %v at its merge: this case proves nothing", got, m.At, tc.mLine)
			}
			if m.State != workflow.TaskVerifying {
				t.Errorf("task m, done at its merge, loads %s on the verifying issue, want verifying", m.State)
			}
			if a.State != workflow.TaskDone {
				t.Errorf("task a, done on the verifying issue, loads %s, want done: its line %v holds no merge", a.State, linePhases(a))
			}
		})
	}
	t.Run("no plan rows", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Verifying, nil)
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
				if _, err := tx.Exec(ctx, `delete from `+table+` where issue = $1`, issueKey); err != nil {
					return err
				}
			}
			return nil
		})
		if got, want := readStanding(r), (storedStanding{own: record.IssueVerifying, copied: phase.Verifying}); !reflect.DeepEqual(got, want) {
			t.Fatalf("the case stored %+v, want %+v: this case proves nothing", got, want)
		}
		s := r.load(workflow.Event{})
		if len(s.Tasks) != 1 || s.Tasks[0].ID != "" {
			t.Fatalf("the issue with no plan rows loads the tasks %+v, want its one task \"\"", s.Tasks)
		}
		task := s.Tasks[0]
		today := []workflow.Phase{workflow.Planning, impl, workflow.Testing, review, workflow.Accepting, workflow.Retro, workflow.Merging}
		if got := linePhases(task); !reflect.DeepEqual(got, today) {
			t.Fatalf("the one task loads the line %v, want today's line %v, which ends in the merge", got, today)
		}
		if task.State != workflow.TaskVerifying || task.At != 0 {
			t.Errorf("the one task loads %s at place %d, want verifying at place 0", task.State, task.At)
		}
	})
}
