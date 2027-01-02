//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestEachAttemptRunsAsItsReaderFromItsFirstStatement(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	var observed []string
	request.request.observe = func(_ context.Context, sql string, _ []any) { observed = append(observed, sql) }
	const asRole = `select current_user::text`
	viewed := WithViewer(t.Context(), Viewer{Person: "carol@example.com", Sees: []string{"PUB"}})
	for _, refused := range []bool{true, false} {
		ctx, attempt := WithAttempt(viewed)
		if refused {
			if err := attempt.ArmConflict(ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: BeforeStatement, Statement: asRole}); err != nil {
				t.Fatal(err)
			}
		}
		observed = nil
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
			t.Errorf("the first statement of an attempt reads %v, want the reader's own row 1", got)
		}
		var role string
		err = tx.QueryRow(ctx, asRole).Scan(&role)
		if attempt.RefusedWith(err) != refused || !refused && role != RequestRole {
			t.Errorf("an attempt that is to be refused: %t; it runs as %q: %v", refused, role, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if want := []string{probeRows, asRole}; !slices.Equal(observed, want) {
			t.Errorf("the observer saw %q, want %q", observed, want)
		}
	}
}
