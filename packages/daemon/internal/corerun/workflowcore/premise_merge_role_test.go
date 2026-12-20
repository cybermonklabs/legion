package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Every place of a loaded line is a step's phase, never one an issue stands at between steps
// (admitted, held, awaiting_children, verifying, done), and every place whose phase is merging is
// worked by the merger, on its claim: the copy's contract MergerMerges and its contract that a line
// holds step phases alone, which the finish of a merge at the merger's report alone rests on. Each
// shape of line the loader builds is read: today's line of a run with no plan rows, a plan whose
// task merges after its retro, a merge beside the retro, two merging tasks, and a step stored under
// the merger's role, which loads as a step and puts no merge on the line. Each case counts its places
// and its merges, so a case that loads none fails rather than passing over nothing.
func TestPremiseEveryMergeTheLoaderGivesIsTheMergers(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name    string
		attests bool
		tasks   []contractTask
		stand   func(ctx context.Context, tx pgx.Tx) error
		merges  int
	}{
		{name: "today's line of a run with no plan rows", merges: 1},
		{name: "a plan whose task merges after its retro", tasks: []contractTask{{id: "a", roles: pair}, {id: "m", needs: []string{"a"}, roles: pair}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "m", contractMerge, record.TaskRunning)
			}, merges: 1},
		{name: "a merge beside the retro", attests: true, tasks: []contractTask{{id: "a", roles: pair}, {id: "m", needs: []string{"a"}, roles: pair}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "m", contractMerge, record.TaskRunning)
			}, merges: 1},
		{name: "two merging tasks", tasks: []contractTask{{id: "a", needs: []string{"c"}, roles: pair}, {id: "b", roles: pair}, {id: "c", roles: pair}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractRetro, record.TaskRunning); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}, merges: 2},
		{name: "a step stored under the merger's role", tasks: []contractTask{{id: "x", roles: []string{"merger", "implementer"}}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "x", contractStep(1), record.TaskRunning)
			}, merges: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			if tc.tasks != nil {
				r.write(func(ctx context.Context, tx pgx.Tx) error { return putContractPlan(ctx, tx, tc.attests, tc.tasks...) })
				r.write(tc.stand)
			}
			s := r.load(workflow.Event{})
			places, merges := 0, 0
			for _, task := range s.Tasks {
				for i, step := range task.Line {
					places++
					switch step.Phase {
					case workflow.Admitted, workflow.Held, workflow.Phase(phase.AwaitingChildren), workflow.Verifying, workflow.Done:
						t.Errorf("task %q's place %d loads the phase %q, which no step runs as", task.ID, i+1, step.Phase)
					}
					if step.Phase != workflow.Merging {
						continue
					}
					merges++
					if step.Role != workflow.Merger || step.Claim == "" {
						t.Errorf("task %q's merge at place %d loads worked by %q on the claim %q, want the merger on its claim",
							task.ID, i+1, step.Role, step.Claim)
					}
				}
			}
			if places == 0 {
				t.Fatalf("the loaded tasks %+v hold no place: this case proves nothing", s.Tasks)
			}
			if merges != tc.merges {
				t.Fatalf("the loaded tasks %+v hold %d merges, want %d: this case proves nothing", s.Tasks, merges, tc.merges)
			}
		})
	}
}
