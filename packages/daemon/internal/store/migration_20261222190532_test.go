package store

import (
	"slices"
	"testing"
)

const retireSpentPointVersion = 20261222190532

func TestTheSpentPointIndexMigrationRetiresAndRestoresTheOldHighWaterQuery(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, retireSpentPointVersion-1)
	execAll(t, st, `insert into core_events (core, subject, key, at, source_at, effects) values
		('workflow', 'LEGION-1', 'point:LEGION:12', 1, 1, '[]'),
		('workflow', 'LEGION-2', 'point:LEGION:40', 1, 1, '[]'),
		('workflow', 'ACME-1', 'point:ACME:900', 1, 1, '[]'),
		('other', 'LEGION-1', 'point:LEGION:901', 1, 1, '[]'),
		('workflow', 'LEGION-1', 'point:LEGION:step:9:outage:LEGION-1', 1, 1, '[]'),
		('workflow', 'LEGION-1', 'point:LEGION:9223372036854775808', 1, 1, '[]')`)
	const definitions = `select 'index ' || pg_get_indexdef(oid) from pg_class
		where oid = to_regclass('core_events_spent_point')
		union all
		select 'function ' || pg_get_functiondef(oid) from pg_proc
		where oid = to_regprocedure('legion_spent_point_id(text)')
		order by 1`
	before := rowsAsText(t, st, definitions)
	if len(before) != 2 {
		t.Fatalf("before retirement, want both the spent-point index and function installed; got %q", before)
	}

	// Migrate the embedded release before looking up its way back. Without the retirement
	// migration, this succeeds but the catalog still has both objects.
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the release that retires the spent-point index: %v", err)
	}
	if got := rowsAsText(t, st, definitions); len(got) != 0 {
		t.Fatalf("the release did not retire the spent-point objects: %q", got)
	}

	if err := runWayBack(t, st, wayBackOf(t, retireSpentPointVersion, "the spent-point index retirement")); err != nil {
		t.Fatalf("run the spent-point index retirement's way back: %v", err)
	}
	if got := rowsAsText(t, st, definitions); !slices.Equal(got, before) {
		t.Fatalf("the way back restored spent-point definitions %q, want the original %q", got, before)
	}
	// This is the high-water read the older daemon used when creating a project row.
	const highWater = `select coalesce(max(legion_spent_point_id(key)), 0)::text
		from core_events where core = $1 and split_part(key, ':', 2) = $2 and legion_spent_point_id(key) is not null`
	if got := rowsAsText(t, st, highWater, "workflow", "LEGION"); !slices.Equal(got, []string{"40"}) {
		t.Fatalf("the older daemon's high-water query returned %q, want 40", got)
	}

	if applied, err := st.Migrate(t.Context()); err != nil || applied != 1 {
		t.Fatalf("migrate after the way back: applied %d, error %v; want the retirement migration alone", applied, err)
	}
	if got := rowsAsText(t, st, definitions); len(got) != 0 {
		t.Fatalf("the second retirement left spent-point objects: %q", got)
	}
}
