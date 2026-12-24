package engine_test

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// storeRig is a database clone of its own with the daemon's schema and the test's own tables.
func storeRig(t *testing.T, tables string) *store.Store {
	t.Helper()
	st := testpg.CloneStore(t, "legion_engine_test")
	if tables != "" {
		if _, err := st.Pool().Exec(context.Background(), tables); err != nil {
			t.Fatalf("create the test's tables: %v", err)
		}
	}
	return st
}

func finalFactOwners(t *testing.T, kind engine.Kind) *engine.Owners {
	t.Helper()
	owners, err := engine.NewOwners([]engine.Kind{kind}, []engine.Owned{{Kind: kind, Owner: "test", Repeat: engine.Final}})
	if err != nil {
		t.Fatal(err)
	}
	return owners
}

// count is the one number sql answers on st.
func count(t *testing.T, st *store.Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// marked reports whether st holds the test source's mark of eventID.
func marked(t *testing.T, st *store.Store, eventID string) bool {
	t.Helper()
	return count(t, st, `select count(*) from processed_events where source = 'test' and event_id = $1`, eventID) == 1
}

// insert is a task's write of value into table, which has one text column v.
func insert(ctx context.Context, tx pg.Tx, table, value string) error {
	_, err := tx.Exec(ctx, pg.Write(`insert into `+table+` (v) values ($1)`, value))
	return err
}

// writeTask is a task on keys of root whose body writes value into table.
func writeTask(st *store.Store, name string, root engine.Root, table, value string, keys ...engine.Key) engine.Task {
	return engine.Task{Name: name, Keys: keys, Root: root, Open: engine.Write(st.PG(),
		func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, insert(ctx, tx, table, value)
		})}
}
