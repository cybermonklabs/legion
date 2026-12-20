package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// 20261217084910 adds core_point to the predicate of outbox_project_kind_due, beside the lifecycle
// lane's kinds. Migrated through the version below it, the index names no core_point; the
// migration adds it and changes no other index of the outbox; its way back, run twice, leaves the
// schema of the version below; and the roll forward applies it again, to the upgraded schema.
func TestTheCorePointDueIndexUpgradeWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	const version = 20261217084910
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	const index = `select indexdef from pg_indexes where schemaname = current_schema()
		and tablename = 'outbox' and indexname = 'outbox_project_kind_due'`
	if got := rowsAsText(t, st, index); len(got) != 1 || strings.Contains(got[0], "core_point") {
		t.Fatalf("outbox_project_kind_due before the migration = %q, want the one index, naming no core_point", got)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want 1", applied)
	}
	if got := rowsAsText(t, st, index); len(got) != 1 || !strings.Contains(got[0], "'core_point'") || !strings.Contains(got[0], "'wait_due'") {
		t.Fatalf("outbox_project_kind_due after the migration = %q, want the one index, naming core_point beside the lifecycle kinds", got)
	}
	upgraded := schemaShape(t, st)
	if extra, missing := shapeDiff(upgraded, before); len(extra) != 2 || len(missing) != 1 ||
		!strings.HasPrefix(missing[0], "index outbox_project_kind_due ") {
		t.Fatalf("the migration changed the schema by extra %q and missing %q; want only outbox_project_kind_due's predicate and its version", extra, missing)
	}

	block := wayBackOf(t, version, "core point due index")
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := schemaShape(t, st); !slices.Equal(got, before) {
			extra, missing := shapeDiff(got, before)
			t.Fatalf("way back run %d left a schema other than the version below's: extra %q; missing %q", run, extra, missing)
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
