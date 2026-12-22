package workflowcore_test

import (
	"cmp"
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestWorkflowLoaderSortsStepRowsByTaskPlaceAndRole(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false,
			contractTask{id: "z", roles: []string{"implementer"}},
			contractTask{id: "a", roles: []string{"tester"}}); err != nil {
			return err
		}
		store := record.NewStore()
		for _, row := range []record.PhaseRow{
			{Issue: issueKey, StepTask: "z", StepPlace: 1, Role: claim.RoleImplementer, HandoffCommit: "z-head", CompletedAt: epoch},
			{Issue: issueKey, StepTask: "a", StepPlace: 1, Role: claim.RoleTester, HandoffCommit: "a-head", CompletedAt: epoch},
		} {
			if err := store.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		stored, err := store.Phases(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		z := slices.IndexFunc(stored, func(row record.PhaseRow) bool { return row.StepTask == "z" })
		a := slices.IndexFunc(stored, func(row record.PhaseRow) bool { return row.StepTask == "a" })
		if z < 0 || a <= z {
			t.Errorf("storage rows do not exhibit role-first order: z at %d, a at %d", z, a)
		}
		return nil
	})
	rows := r.load(workflow.NewSettle(ms(epoch))).Rows
	a := slices.IndexFunc(rows, func(row workflow.Row) bool { return row.Task == "a" && row.Commit == "a-head" })
	z := slices.IndexFunc(rows, func(row workflow.Row) bool { return row.Task == "z" && row.Commit == "z-head" })
	if a < 0 || z <= a || !slices.IsSortedFunc(rows, func(x, y workflow.Row) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	}) {
		t.Fatalf("loaded rows do not exhibit task-first order: a at %d, z at %d, rows %+v", a, z, rows)
	}
}
