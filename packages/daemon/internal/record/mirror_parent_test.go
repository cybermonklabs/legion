package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheMirrorTakesAChildOutFromUnderItsParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 5,
			Status: Carry("todo"), Parent: Carry("LEGION-800"), Blockers: Carry[[]string](nil)}))
		children, err := records.DispatchChildren(ctx, tx, []string{"LEGION-800"})
		if err != nil {
			t.Fatalf("read the children of LEGION-800: %v", err)
		}
		if len(children["LEGION-800"]) != 1 {
			t.Fatalf("the children of LEGION-800 = %#v, want the one Dispatch filed under it", children)
		}

		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 6,
			Status: Carry("todo"), Parent: Carry(""), Blockers: Carry[[]string](nil)}))
		children, err = records.DispatchChildren(ctx, tx, []string{"LEGION-800"})
		if err != nil {
			t.Fatalf("read the children of LEGION-800: %v", err)
		}
		if len(children["LEGION-800"]) != 0 {
			t.Fatalf("the children of LEGION-800 = %#v, want none: the child is under no parent now, so nothing of it holds LEGION-800's own first phase", children)
		}
	})
}
