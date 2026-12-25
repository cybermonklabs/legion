package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOutboxLifecyclePauseIndexesUpgradeWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	const version = 20261213032308
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	const indexes = `select indexdef from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname in ('outbox_project_kind_due', 'outbox_pause_due')
		order by indexname`
	oldIndexes := rowsAsText(t, st, indexes)
	if len(oldIndexes) != 2 {
		t.Fatalf("indexes before upgrade = %q, want both existing indexes", oldIndexes)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want 1", applied)
	}
	newIndexes := rowsAsText(t, st, indexes)
	if len(newIndexes) != 2 {
		t.Fatalf("indexes after upgrade = %q, want both replacement indexes", newIndexes)
	}
	for i, index := range newIndexes {
		if index == oldIndexes[i] {
			t.Errorf("upgrade left an index unchanged: %s", index)
		}
	}
	upgraded := schemaShape(t, st)
	if applied := migrateThrough(t, st, version); applied != 0 {
		t.Fatalf("second upgrade applied %d migrations, want 0", applied)
	}

	block := wayBackOf(t, version, "outbox lifecycle and pause indexes")
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := schemaShape(t, st); !slices.Equal(got, before) {
			extra, missing := shapeDiff(got, before)
			t.Fatalf("way back run %d changed the previous schema: extra %q; missing %q", run, extra, missing)
		}
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want 1", applied)
	}
	if got := schemaShape(t, st); !slices.Equal(got, upgraded) {
		extra, missing := shapeDiff(got, upgraded)
		t.Fatalf("roll forward changed the upgraded schema: extra %q; missing %q", extra, missing)
	}
}
