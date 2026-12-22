package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A carry that carries its run keeps each task's witness that its work is on main
// (TakenMergeSource) in the generation it is carried to, byte for byte under the new generation, a
// task whose id holds a ':' and a '#' and a repository whose name holds a '#' among them; a copy
// that starts the plan fresh keeps none. A task that keeps the same witness in the new generation
// already keeps it once, and a task that keeps another witness there fails the carry, which writes
// no second: the record keeps a task's first witness on a generation and never a second.
//
// The fault it catches is a carry that copies the marks past that rule, writing a second witness
// beside the task's first, a record the workflow core's load refuses.
func TestACarryKeepsEachTasksFirstTakenMerge(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	marks := func(tx pgx.Tx, generation string) []string {
		t.Helper()
		ids, err := ProcessedUnder(ctx, tx, TakenMergeSource, planIssue+":"+generation+":")
		must(t, err)
		slices.Sort(ids)
		return ids
	}
	mark := func(tx pgx.Tx, id string) {
		t.Helper()
		_, err := NewStore().MarkProcessed(ctx, tx, TakenMergeSource, id)
		must(t, err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		mark(tx, planIssue+":1:a:sjawhar/legion#42")
		mark(tx, planIssue+":1:a:b#c:org/x#y#7")
		mark(tx, planIssue+":3:a:sjawhar/legion#42")
		mark(tx, planIssue+":4:a:sjawhar/legion#43")
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if got, want := marks(tx, "2"), []string{planIssue + ":2:a:b#c:org/x#y#7", planIssue + ":2:a:sjawhar/legion#42"}; !slices.Equal(got, want) {
			t.Fatalf("the carry with its run marks %q on generation 2, want each task's witness %q", got, want)
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 5, false))
		if got := marks(tx, "5"); len(got) != 0 {
			t.Fatalf("the fresh copy marks %q on generation 5, want none", got)
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, true))
		if got, want := marks(tx, "3"), []string{planIssue + ":3:a:b#c:org/x#y#7", planIssue + ":3:a:sjawhar/legion#42"}; !slices.Equal(got, want) {
			t.Fatalf("the carry onto a generation where a keeps the same witness marks %q there, want each witness once %q", got, want)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		err := NewStore().CarryPlan(ctx, tx, planIssue, 1, 4, true)
		if err == nil {
			t.Errorf("the carry onto a generation where a keeps the witness #43 answered no error, want it refused")
		}
		if got := marks(tx, "4"); slices.Contains(got, planIssue+":4:a:sjawhar/legion#42") {
			t.Errorf("the carry onto a generation where a keeps the witness #43 marks %q there, want no second witness of a", got)
		}
	})
}
