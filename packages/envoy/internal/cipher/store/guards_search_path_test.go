package store_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// tablesSchema is the schema the broker's tables are in: the current schema of st's connections,
// under which the runner created them.
func tablesSchema(t *testing.T, st *store.Store) string {
	t.Helper()
	var schema string
	if err := st.Pool.QueryRow(context.Background(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read the current schema: %v", err)
	}
	return schema
}

// TestASessionOperatorDoesNotLowerTheAppliedGeneration: guard_person_replacement_generations
// refuses new.session_generation < old.session_generation, the rule that keeps the greatest
// replacement the broker applied at an address from moving back — which, as 0047's own comment
// says, "lets a late revoke apply again", ending what the account that holds the address now made.
// `<` is an operator the caller's search_path chooses, so a session that makes a schema of its own
// holding a `<` on bigint that answers false, and lists it before pg_catalog, would have the guard
// admit the lowering. The function is pinned (0047), so pg_catalog's operator takes the comparison
// and the lowering is refused with SQLSTATE 23514.
//
// Control, in the test: with the function's setting reset, the session's operator answers and the
// same lowering passes.
func TestASessionOperatorDoesNotLowerTheAppliedGeneration(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	schema := tablesSchema(t, st)
	const person = "session-operator@example.com"
	if _, err := st.Pool.Exec(ctx, `insert into person_replacement_generations (person, session_generation) values ($1, 7)`, person); err != nil {
		t.Fatalf("seed the applied generation: %v", err)
	}
	lower := func(t *testing.T, setup ...string) error {
		t.Helper()
		tx, err := st.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, step := range append([]string{
			`create schema session_ops`,
			`create function session_ops.never_less(bigint, bigint) returns boolean language sql immutable as 'select false'`,
			`create operator session_ops.< (leftarg = bigint, rightarg = bigint, function = session_ops.never_less)`,
		}, setup...) {
			if _, err := tx.Exec(ctx, step); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
		}
		if _, err := tx.Exec(ctx, `select set_config('search_path', 'session_ops, pg_catalog, `+schema+`', true)`); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, `update `+schema+`.person_replacement_generations set session_generation = 0 where person = $1`, person)
		return err
	}
	if err := lower(t); !isCheckViolation(err) {
		t.Errorf("under a session operator `<` that answers false, lowering the applied generation answered %v; want it refused with SQLSTATE 23514", err)
	}
	if err := lower(t, `alter function `+schema+`.guard_person_replacement_generations() reset search_path`); err != nil {
		t.Errorf("control: with the guard's setting reset, the lowering answered %v; want it to pass under the session's operator", err)
	}
}
