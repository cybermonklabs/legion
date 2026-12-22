package workflowcore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge is not an implementation step, even on a plan that includes both.
// Marking PlaceMerge as implementing would make the core apply the wrong rule.
func TestLoadedMergingStepsNeverImplement(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	state := r.load(workflow.Event{})
	merges, implementations := 0, 0
	for _, task := range state.Tasks {
		for _, step := range task.Line {
			if step.Phase == workflow.Merging {
				merges++
				if step.Implements {
					t.Errorf("task %s has a merging step marked Implements", task.ID)
				}
			} else if step.Implements {
				implementations++
			}
		}
	}
	if merges == 0 || implementations == 0 {
		t.Fatalf("fixture loaded %d merging and %d implementation steps; want both", merges, implementations)
	}
}

// Each taken merge loads its own debt, in task order. Clearing a debt leaves the other
// debt in this generation; carrying the plan to a new generation leaves both debts behind.
func TestTheLoaderReadsEachTasksMergerDebt(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	records := record.NewStore()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		roles := []string{"implementer", "reviewer"}
		if err := putContractPlan(ctx, tx, false,
			contractTask{id: "a", needs: []string{"b"}, roles: roles},
			contractTask{id: "b", roles: roles},
			contractTask{id: "c", needs: []string{"b"}, roles: roles},
		); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "b", contractStep(2), record.TaskDone); err != nil {
			return err
		}
		for _, debt := range []workflow.MergerDebt{{Task: "c", Entry: 9}, {Task: "a", Entry: 5}} {
			if err := standTask(ctx, tx, debt.Task, contractMerge, record.TaskDone); err != nil {
				return err
			}
			if _, err := records.SetMergerOwed(ctx, tx, issueKey, 7, debt.Task, debt.Entry); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `update issues set merger_completion_owed = true where key = $1`, issueKey)
		return err
	})
	requireDebts := func(generation int64, want ...workflow.MergerDebt) {
		t.Helper()
		s := r.load(workflow.Event{})
		if s.Generation != generation || len(s.Tasks) != 3 || !slices.Equal(s.MergerOwed, want) {
			t.Fatalf("loaded generation %d with %d tasks and debts %+v, want generation %d with 3 tasks and debts %+v",
				s.Generation, len(s.Tasks), s.MergerOwed, generation, want)
		}
	}
	requireDebts(7, workflow.MergerDebt{Task: "a", Entry: 5}, workflow.MergerDebt{Task: "c", Entry: 9})

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.SetMergerOwed(ctx, tx, issueKey, 7, "a", 0)
		return err
	})
	requireDebts(7, workflow.MergerDebt{Task: "c", Entry: 9})

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := records.CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set generation = 8, tree_generation = 8, merger_completion_owed = false where key = $1`, issueKey)
		return err
	})
	requireDebts(8)
}
