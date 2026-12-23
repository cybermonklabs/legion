package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The route's half of refs's checks of a catalog change (refs, backlink_definition_test.go):
// refs holds the stored read and the live statement across each migration, and these hold the
// issue read that sends them, GET /api/v1/issues/{key} in each form, with its answer and its
// access-log line's count_source. Each case is a process of this build that holds its definition
// with every issue counted but for one comment naming cited (newBacklinkFormRig, citeUncounted),
// so cited's stored count, one below its Q(NULL), is told from its live count; no identity loop
// runs, so the process keeps the definition it registered across the migration, as a process does
// until its identity loop refreshes.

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
//
//nolint:paralleltest // its cases swap the default logger (captureLog, logtest.SetDefault).
func TestAProcessAcrossACatalogChange(t *testing.T) {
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
			rig.applyRigMigration(t, rig.newestRigMigration(t)+1, countedColumnTypeMigration)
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
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTwoBuildsKeepTheirOwnDependencyLists(t *testing.T) {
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

// catalogRouteProgress holds every stored part, generation and count timestamp of the rig's
// definition, its fill progress, and how many definitions exist. A stamp refresh changes none.
func catalogRouteProgress(t *testing.T, rig *backlinkFormRig) string {
	t.Helper()
	var progress string
	if err := rig.raw.Pool.QueryRow(context.Background(), `
		select pg_catalog.jsonb_build_array(
			(select pg_catalog.jsonb_agg(to_jsonb(c) order by c.issue_key, c.part)
				from issue_backlink_counts c where c.definition_id = $1),
			(select pg_catalog.jsonb_build_array(d.id, d.fill_started_at, d.fill_ended_at)
				from issue_backlink_count_definitions d where d.id = $1),
			(select count(*) from issue_backlink_count_definitions))::text
	`, rig.definition).Scan(&progress); err != nil {
		t.Fatalf("read the stored parts and fill progress: %v", err)
	}
	return progress
}

// routeCatalogStamp reads the persisted stamp and the current full fingerprint over the reading
// definition's own dependency lists, without calling any new production helper.
func routeCatalogStamp(t *testing.T, rig *backlinkFormRig) (stamp, fingerprint string) {
	t.Helper()
	if err := rig.raw.Pool.QueryRow(context.Background(), `
		select d.catalog_rows, public.issue_backlink_count_fingerprint_of(
			array(select pg_catalog.jsonb_array_elements_text(d.inputs->'relations')),
			array(select pg_catalog.jsonb_array_elements_text(d.inputs->'views')),
			array(select pg_catalog.jsonb_array_elements_text(d.inputs->'functions')))
		from issue_backlink_count_definitions d where d.id = $1
	`, rig.definition).Scan(&stamp, &fingerprint); err != nil {
		t.Fatalf("read the stored stamp and current fingerprint: %v", err)
	}
	return stamp, fingerprint
}

// TestACatalogRowChangeKeepsTheDefinitionAndCounts holds the real route across an identical-text
// recreation of a counted function. Both forms answer the original stored value and log stored
// before and after one controlled identity refresh, under exactly the same definition and with no
// count or refill. The fingerprint fallback keeps reads stored until the refresh stores G2.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestACatalogRowChangeKeepsTheDefinitionAndCounts(t *testing.T) {
	ctx := context.Background()
	rig := countedFormRig(t)
	logged := captureLog(t)
	requireRouteKeeps(t, rig, logged, "before recreating the counted function")
	before := catalogRouteProgress(t, rig)
	stamp, fingerprint := routeCatalogStamp(t, rig)
	var text, version string
	if err := rig.raw.Pool.QueryRow(ctx, `
		select pg_catalog.pg_get_functiondef(p.oid), p.xmin::text from pg_catalog.pg_proc p
		where p.oid = pg_catalog.to_regprocedure('public.' || $1)
	`, blockRefListedSignature).Scan(&text, &version); err != nil {
		t.Fatalf("read the counted function: %v", err)
	}
	rig.applyRigMigration(t, rig.newestRigMigration(t)+1, text)
	var recreated string
	if err := rig.raw.Pool.QueryRow(ctx, `
		select p.xmin::text from pg_catalog.pg_proc p
		where p.oid = pg_catalog.to_regprocedure('public.' || $1)
	`, blockRefListedSignature).Scan(&recreated); err != nil {
		t.Fatal(err)
	}
	if recreated == version {
		t.Fatal("recreating the function did not move its catalog row version")
	}
	if unchanged, current := routeCatalogStamp(t, rig); unchanged != stamp || current != fingerprint {
		t.Fatalf("the recreation changed the stored stamp or full fingerprint: (%q, %q) became (%q, %q)", stamp, fingerprint, unchanged, current)
	}
	requireRouteKeeps(t, rig, logged, "after the identical-text recreation and before the refresh")

	if err := rig.identity.Refresh(ctx); err != nil {
		t.Fatalf("run one controlled identity refresh: %v", err)
	}
	if held, ok := rig.identity.Current(); !ok || held.ID != rig.definition || held.Catalog != fingerprint {
		t.Errorf("the refresh holds %+v (%v), want the original definition %s over %s", held, ok, rig.definition, fingerprint)
	}
	if moved, current := routeCatalogStamp(t, rig); moved == stamp || current != fingerprint {
		t.Errorf("the refresh left stamp %q and fingerprint %q, want a moved stamp under %q", moved, current, fingerprint)
	}
	requireRouteKeeps(t, rig, logged, "after one identity refresh without a worker pass")
	if after := catalogRouteProgress(t, rig); after != before {
		t.Errorf("the refresh or reads changed stored parts, generations or fill progress:\nbefore %s\nafter  %s", before, after)
	}
}

// TestStartupRefreshRepairsTheCatalogRowStamp starts a fresh serving identity over a persisted
// stale stamp. Its pre-serving Refresh repairs the stamp on the existing definition; its first
// reads answer the old stored count, not the owed write's live count, without recounting.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestStartupRefreshRepairsTheCatalogRowStamp(t *testing.T) {
	ctx := context.Background()
	rig := countedFormRig(t)
	logged := captureLog(t)
	before := catalogRouteProgress(t, rig)
	stamp, fingerprint := routeCatalogStamp(t, rig)
	if _, err := rig.raw.Pool.Exec(ctx, `
		update issue_backlink_count_definitions set catalog_rows = 'stale-at-startup' where id = $1
	`, rig.definition); err != nil {
		t.Fatal(err)
	}

	fresh := refs.NewBacklinkIdentity(rig.raw.Pool, "backlink-restarted-route", nil)
	if err := fresh.Refresh(ctx); err != nil {
		t.Fatalf("refresh the fresh identity before serving: %v", err)
	}
	if held, ok := fresh.Current(); !ok || held.ID != rig.definition || held.Catalog != fingerprint {
		t.Errorf("startup holds %+v (%v), want the original definition %s over %s", held, ok, rig.definition, fingerprint)
	}
	if repaired, current := routeCatalogStamp(t, rig); repaired != stamp || repaired == "stale-at-startup" || current != fingerprint {
		t.Errorf("startup kept stamp %q and fingerprint %q, want (%q, %q) before its first serving read", repaired, current, stamp, fingerprint)
	}
	rig.identity = fresh
	rig.deps.BacklinkCounts = fresh
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), rig.deps).Wait)
	rig.handler = mux
	requireRouteKeeps(t, rig, logged, "the fresh identity's first serving reads after Refresh")
	if after := catalogRouteProgress(t, rig); after != before {
		t.Errorf("startup or reads changed stored parts, generations or fill progress:\nbefore %s\nafter  %s", before, after)
	}
}
