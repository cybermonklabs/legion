package api

import (
	"context"
	"strconv"
	"testing"
)

// The route's half of refs's checks of a catalog change (refs, backlink_definition_test.go):
// refs holds the stored read and the live statement across each migration, and these hold the
// issue read that sends them, GET /api/v1/issues/{key} in each form, with its answer and its
// access-log line's count_source. Each case is a process of this build that holds its definition
// with every issue counted but for one comment naming cited (newBacklinkFormRig, citeUncounted),
// so cited's stored count, one below its Q(NULL), is told from its live count; no identity timer
// runs, so the process keeps the definition it registered across the migration, as a process does
// for the second before its timer ticks.

// requireRouteMisses holds cited's reads after a migration that turns the definition's stored
// counts into misses: the new page's form answers null, sends no count statement and logs
// count_source=none; today's page's form answers Q(NULL) through the live statement, in its second
// batch, and logs count_source=live.
func requireRouteMisses(t *testing.T, rig *backlinkFormRig, logged *logBuffer, when string) {
	t.Helper()
	q := rig.q(t, rig.cited)
	rig.requireForm(t, rig.cited, "stored", "alice", nil, countTrace{stored: true, asks: true})
	rig.requireForm(t, rig.cited, "stored_or_live", "alice", &q, countTrace{stored: true, live: 2, asks: true})
	for form, source := range map[string]string{"stored": "none", "stored_or_live": "live"} {
		target := withCountForm("/api/v1/issues/"+rig.cited, form)
		_, line := issueReadLine(t, rig.handler, logged, target)
		requireCountSource(t, when+", GET "+target, line, source)
	}
}

// requireRouteKeeps holds cited's reads after a migration that changes nothing the count reads:
// both forms answer the stored count, Q(NULL) − 1, send no count statement and log
// count_source=stored.
func requireRouteKeeps(t *testing.T, rig *backlinkFormRig, logged *logBuffer, when string) {
	t.Helper()
	stored := rig.q(t, rig.cited) - 1
	for _, form := range []string{"stored", "stored_or_live"} {
		rig.requireForm(t, rig.cited, form, "alice", &stored, countTrace{stored: true, asks: true})
		target := withCountForm("/api/v1/issues/"+rig.cited, form)
		_, line := issueReadLine(t, rig.handler, logged, target)
		requireCountSource(t, when+", GET "+target, line, "stored")
	}
}

// countedFormRig is a backlinkFormRig with every issue counted but for one comment naming cited.
func countedFormRig(t *testing.T) *backlinkFormRig {
	t.Helper()
	rig := newBacklinkFormRig(t, true)
	rig.settle(t)
	rig.citeUncounted(t)
	return rig
}

// freeRigMigrationBelow is the highest version below version that the rig's database records no
// migration of.
func (r *backlinkFormRig) freeRigMigrationBelow(t *testing.T, version int64) int64 {
	t.Helper()
	var free int64
	if err := r.raw.Pool.QueryRow(context.Background(), `
		select max(v) from pg_catalog.generate_series($1::bigint - 1000, $1::bigint - 1) v where not exists (select 1 from schema_migrations where version = v)
	`, version).Scan(&free); err != nil {
		t.Fatalf("find a migration number below %d: %v", version, err)
	}
	return free
}

// TestAProcessAcrossACatalogChange holds, through the route, what refs's check of the same name
// holds of the stored read: a migration that commits while the process serves, numbered above the
// newest applied or below it, and that replaces block_ref_listed's body, or makes block_ref_listed
// call a new helper and then changes only the helper, or changes the type of a column the
// statement reads, turns cited's read into a miss at once: the new page's form null, today's form
// Q(NULL) through the live statement. A migration that changes the type of a column of a counted
// relation the statement does not read (unread-column-type-kept), makes an unrelated table, or adds
// to issues a column the statement does not read leaves both forms answering the stored count,
// with count_source=stored.
func TestAProcessAcrossACatalogChange(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	for _, row := range []struct {
		name string
		// migrate applies the row's migration, or its migrations each followed by require.
		migrate func(t *testing.T, rig *backlinkFormRig, require func(when string))
		kept    bool
	}{
		{name: "counted-function-newer-migration", migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			rig.applyRigMigration(t, rig.newestRigMigration(t)+1, rig.changedBlockRefListed(t, "a later migration's body"))
			require("once the migration committed")
		}},
		{name: "counted-function-lower-numbered-after-higher", migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			rig.applyRigMigration(t, rig.freeRigMigrationBelow(t, rig.newestRigMigration(t)), rig.changedBlockRefListed(t, "a lower-numbered migration's body"))
			require("once the lower-numbered migration committed")
		}},
		{name: "helper-only-after-body-change", migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			newest := rig.newestRigMigration(t)
			rig.applyRigMigration(t, newest+1, `
				create function public.backlink_listed_helper(to_types text[], to_id text) returns boolean language sql stable as $$
				  select $1 is null or not exists (select 1 from document_blocks t where t.node_id = $2 and not (t.type = any($1)))
				$$;
				create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$
				  select public.backlink_listed_helper($1, $2)
				$$`)
			require("after the first migration")
			rig.applyRigMigration(t, newest+2, `
				create or replace function public.backlink_listed_helper(to_types text[], to_id text) returns boolean language sql stable as $$
				  select to_types is null or not exists (select 1 from document_blocks t where t.node_id = to_id and not (t.type = any(to_types)))
				$$`)
			require("after the second migration")
		}},
		{name: "counted-column-type", migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			rig.applyRigMigration(t, rig.newestRigMigration(t)+1, `alter table public.document_blocks alter column type type character varying(200)`)
			require("once the migration committed")
		}},
		{name: "unread-column-type-kept", kept: true, migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			rig.applyRigMigration(t, rig.newestRigMigration(t)+1, `alter table public.document_blocks alter column excerpt type character varying(100000)`)
			require("after the migration")
		}},
		{name: "unrelated-table", kept: true, migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			rig.applyRigMigration(t, rig.newestRigMigration(t)+1, unrelatedTableMigration)
			require("after the migration")
		}},
		{name: "unread-column", kept: true, migrate: func(t *testing.T, rig *backlinkFormRig, require func(string)) {
			rig.applyRigMigration(t, rig.newestRigMigration(t)+1, unreadColumnMigration)
			require("after the migration")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := countedFormRig(t)
			logged := captureLog(t)
			requireRouteKeeps(t, rig, logged, "before the migration")
			row.migrate(t, rig, func(when string) {
				t.Helper()
				if row.kept {
					requireRouteKeeps(t, rig, logged, when)
				} else {
					requireRouteMisses(t, rig, logged, when)
				}
			})
		})
	}
}

// TestTwoBuildsKeepTheirOwnDependencyLists holds, through the route, build A's half of refs's
// check of the same name: a migration replaces only block_ref_listed's body, which A's lists name,
// and A's read misses at once, its new page's form null with count_source=none and today's form
// Q(NULL) through the live statement with count_source=live, while A's process still holds the
// definition it registered. Build B, whose statement calls no block_ref_listed, is a statement of
// the check's own that only refs's test code can build (WithCountStatement, with its lists read
// from that statement's own pg_depend rows) and that no server of this build serves, so refs's
// check holds B's stored count, answered across the same migration, through the statement of the
// stored read the route sends, bound to B's lists.
func TestTwoBuildsKeepTheirOwnDependencyLists(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	rig := countedFormRig(t)
	logged := captureLog(t)
	requireRouteKeeps(t, rig, logged, "before the migration")
	version := rig.newestRigMigration(t) + 1
	rig.applyRigMigration(t, version, rig.changedBlockRefListed(t, "a migration B's statement does not read"))
	if held, ok := rig.identity.Current(); !ok || held.ID != rig.definition {
		t.Fatalf("after migration %d A's process holds %+v (%v), want its definition %s", version, held, ok, rig.definition)
	}
	requireRouteMisses(t, rig, logged, "once migration "+strconv.FormatInt(version, 10)+" committed")
}
