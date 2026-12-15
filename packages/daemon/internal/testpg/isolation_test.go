package testpg

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// isolationSource is the processed_events source this file's rows carry, so a count of it reads
// these tests' rows and nothing a migration wrote.
const isolationSource = "legion_testpg_isolation"

// A test's rows are its own. The first subtest writes rows into its clone and ends, which hands
// that clone to its drop; the second, a test that starts after it, takes a clone of its own and
// finds none of those rows. A clone made while the writer's is still open finds none either. A
// harness that handed a later test the writer's database, or a copy of it, fails here.
func TestACloneHoldsNoRowAnotherTestWrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a test writes rows", func(t *testing.T) {
		writer := ClonePool(t, "legion_testpg_isolation")
		if _, err := writer.Exec(ctx, `insert into processed_events (source, event_id)
			select $1, 'event-' || n from generate_series(1, 3) n`, isolationSource); err != nil {
			t.Fatalf("write the rows: %v", err)
		}
		if written := isolationRows(t, writer); written != 3 {
			t.Fatalf("the writer reads %d of its own rows, want 3", written)
		}
		if beside := isolationRows(t, ClonePool(t, "legion_testpg_isolation")); beside != 0 {
			t.Errorf("a clone made while the writer's is open holds %d of its rows, want none", beside)
		}
	})
	t.Run("a later test reads", func(t *testing.T) {
		if later := isolationRows(t, ClonePool(t, "legion_testpg_isolation")); later != 0 {
			t.Errorf("a later test's clone holds %d rows the writer wrote, want none", later)
		}
	})
}

func isolationRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from processed_events where source = $1", isolationSource).Scan(&rows); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	return rows
}
