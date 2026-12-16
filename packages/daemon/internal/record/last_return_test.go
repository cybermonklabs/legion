package record_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A hand-over that carries its run copies each task's last head_failed return with its counts
// (design row 1 of INFRA-3570): the run goes on at the same head, so a later failure there makes no
// second return. The copy that starts the plan from its start holds no return. The control is
// SetLastReturn's zero return, which clears it.
func TestACarriedPlanKeepsEachTasksLastReturn(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	kept := LastReturn{Head: "0123456789abcdef0123456789abcdef01234567", Failing: []string{"unit", "build"}}
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, SetLastReturn(ctx, tx, planIssue, 1, "a", kept))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))

		carried, err := LastReturnsOf(ctx, tx, planIssue, 2)
		must(t, err)
		if want := map[string]LastReturn{"a": kept}; !reflect.DeepEqual(carried, want) {
			t.Fatalf("the last returns of the plan carried with its run = %+v, want %+v", carried, want)
		}
		fresh, err := LastReturnsOf(ctx, tx, planIssue, 3)
		must(t, err)
		if len(fresh) != 0 {
			t.Fatalf("the last returns of the plan copied from its start = %+v, want none", fresh)
		}
		must(t, SetLastReturn(ctx, tx, planIssue, 2, "a", LastReturn{}))
		if cleared, err := LastReturnsOf(ctx, tx, planIssue, 2); err != nil || len(cleared) != 0 {
			t.Fatalf("the last returns after the clear = %+v, %v; want none", cleared, err)
		}
	})
}
