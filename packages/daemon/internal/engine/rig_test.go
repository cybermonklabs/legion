package engine_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/engine"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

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

func count(t *testing.T, st *store.Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func marked(t *testing.T, st *store.Store, eventID string) bool {
	t.Helper()
	return count(t, st, `select count(*) from processed_events where source = 'test' and event_id = $1`, eventID) == 1
}

func insert(ctx context.Context, tx pg.Tx, table, value string) error {
	_, err := tx.Exec(ctx, pg.Write(`insert into `+table+` (v) values ($1)`, value))
	return err
}

func writeTask(st *store.Store, name string, root engine.Root, table, value string, keys ...engine.Key) engine.Task {
	return engine.Task{Name: name, Keys: keys, Root: root, Open: engine.Write(st.PG(),
		func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, insert(ctx, tx, table, value)
		})}
}
