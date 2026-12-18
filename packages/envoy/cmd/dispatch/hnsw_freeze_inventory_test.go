package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first freeze pass names the whole catalog class, not just the tables it vacuums. Its
// inventory line follows the pass's table attempts, so that line also lets the test check that a
// below-threshold table got no run line without racing an unfinished pass.
func TestTheFirstFreezePassNamesEveryHNSWTableAndItsAge(t *testing.T) {
	// Not parallel: the fixture advances the server-wide xid counter, and its young table must
	// stay below the threshold through the first pass.
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	// Build before staging the ages: compilation must not spend the young table's headroom.
	binary := cmdtest.Build(t, "envoy-dispatch")
	// A test binary of another package on this server can hold a transaction id across the whole
	// fixture. This row holds one, through the first pass, so the young table must be young
	// whatever runs in another database.
	holdXidElsewhere(t)
	const threshold = int64(10000)
	const (
		above            = "freeze_inventory.above_threshold"
		below            = "freeze_inventory.below_threshold"
		plain            = "freeze_inventory.without_hnsw"
		inventoryMessage = "dispatch: HNSW freeze inventory"
		runMessage       = "dispatch: HNSW freeze"
	)
	for _, statement := range []string{
		`create schema freeze_inventory`,
		`create table freeze_inventory.above_threshold (id integer primary key, embedding vector(3))
			with (autovacuum_enabled = false)`,
		`insert into freeze_inventory.above_threshold values (1, '[1,0,0]')`,
		`create index above_threshold_cosine on freeze_inventory.above_threshold
			using hnsw (embedding vector_cosine_ops)`,
		`create table freeze_inventory.without_hnsw (id integer primary key, embedding vector(3))
			with (autovacuum_enabled = false)`,
		`insert into freeze_inventory.without_hnsw values (0, '[1,0,0]')`,
		// Each insert assigns a subtransaction an xid, then rolls its row back. This ages the
		// first two tables in one round trip, without changing any server-wide setting or
		// editing pg_catalog. A top-level pg_current_xact_id() alone would reuse one xid.
		`do $$
		begin
			for i in 1..20000 loop
				begin
					insert into freeze_inventory.without_hnsw values (1, '[0,1,0]');
					raise exception 'roll back the xid fixture';
				exception when raise_exception then
					null;
				end;
			end loop;
		end
		$$`,
		`create table freeze_inventory.below_threshold (id integer primary key, embedding vector(3))
			with (autovacuum_enabled = false)`,
		`insert into freeze_inventory.below_threshold values (1, '[0,0,1]')`,
		`create index below_threshold_cosine on freeze_inventory.below_threshold
			using hnsw (embedding vector_cosine_ops)`,
		// A new table's relfrozenxid is the oldest xid then running in any database, so a
		// transaction of another database begun before the fixture makes this table as old as
		// the first. A VACUUM's cutoff counts only this database's sessions, none of which holds
		// a snapshot now, so the freeze makes it young whatever runs elsewhere.
		`vacuum (freeze) freeze_inventory.below_threshold`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("stage the HNSW inventory fixture: %v", err)
		}
	}
	var validIndexes int
	if err := database.Pool.QueryRow(ctx, `select count(*)
		from pg_catalog.pg_index i
		join pg_catalog.pg_class idx on idx.oid = i.indexrelid
		join pg_catalog.pg_am am on am.oid = idx.relam
		where i.indrelid in ('freeze_inventory.above_threshold'::regclass,
			'freeze_inventory.below_threshold'::regclass)
			and am.amname = 'hnsw' and i.indisvalid and i.indisready`).Scan(&validIndexes); err != nil {
		t.Fatalf("read the fixture's valid HNSW indexes: %v", err)
	}
	if validIndexes != 2 {
		t.Fatalf("fixture has %d valid, ready HNSW indexes, want one on each side of the threshold", validIndexes)
	}

	// This oracle reads every HNSW table independently of the worker's implementation. In
	// particular, embeddings has several HNSW indexes but belongs in the inventory only once.
	type catalogTable struct {
		frozenXID string
		ageBefore int64
	}
	want := map[string]catalogTable{}
	rows, err := database.Pool.Query(ctx, `select
		pg_catalog.format('%I.%I', n.nspname, c.relname), c.relfrozenxid::text,
		pg_catalog.age(c.relfrozenxid)::bigint
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'm') and c.relpersistence <> 't' and exists (
			select 1 from pg_catalog.pg_index i
			join pg_catalog.pg_class idx on idx.oid = i.indexrelid
			join pg_catalog.pg_am am on am.oid = idx.relam
			where i.indrelid = c.oid and am.amname = 'hnsw'
		)
		order by n.nspname, c.relname`)
	if err != nil {
		t.Fatalf("read the expected HNSW inventory from pg_catalog: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var table catalogTable
		if err := rows.Scan(&name, &table.frozenXID, &table.ageBefore); err != nil {
			t.Fatalf("read an HNSW table and its age from pg_catalog: %v", err)
		}
		want[name] = table
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read every HNSW table from pg_catalog: %v", err)
	}
	for _, name := range []string{above, below, "public.embeddings"} {
		if _, ok := want[name]; !ok {
			t.Fatalf("the fixture's catalog inventory omits %s: %+v", name, want)
		}
	}
	if _, ok := want[plain]; ok {
		t.Fatalf("the fixture's catalog inventory includes %s, which has no HNSW index", plain)
	}
	if want[above].ageBefore <= threshold || want[below].ageBefore >= threshold {
		t.Fatalf("fixture must straddle threshold %d: %s age=%d, %s age=%d",
			threshold, above, want[above].ageBefore, below, want[below].ageBefore)
	}
	var plainAge int64
	if err := database.Pool.QueryRow(ctx, `select pg_catalog.age(relfrozenxid)::bigint
		from pg_catalog.pg_class where oid = 'freeze_inventory.without_hnsw'::regclass`).Scan(&plainAge); err != nil {
		t.Fatalf("read the non-HNSW table's age: %v", err)
	}
	if plainAge <= threshold {
		t.Fatalf("non-HNSW fixture age=%d, want above threshold %d so only its index class excludes it", plainAge, threshold)
	}
	t.Logf("catalog inventory before startup: %+v; threshold=%d; non-HNSW %s age=%d", want, threshold, plain, plainAge)

	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: binary,
		Env: map[string]string{
			"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": strconv.FormatInt(threshold, 10),
		},
	})
	process.waitHealthy(t)
	// Only the threshold is overridden, under the fixture's DISPATCH_TEST_HOOKS=1. An hourly
	// loop must make its first pass at startup; shortening its interval would hide that defect.
	inventory := testwait.Until(t,
		"the first HNSW freeze pass to log its complete startup inventory (including below-threshold tables, distinct from vacuum run lines)",
		func() (withOutput[string], bool) {
			for raw := range strings.Lines(process.Output.String()) {
				line, whole := strings.CutSuffix(raw, "\n")
				if whole && logAttributes(line)["msg"] == inventoryMessage {
					return readWith(line, process.Output), true
				}
			}
			select {
			case <-process.Exited:
				t.Fatalf("Dispatch exited without the startup HNSW inventory; a vacuum run line is not an inventory:\n%s", process.Output.String())
			default:
			}
			return readWith("missing startup HNSW inventory; below-threshold tables still need an inventory entry, not a vacuum run line", process.Output), false
		}).read
	attributes := logAttributes(inventory)
	if attributes["level"] != "INFO" || attributes["threshold"] != strconv.FormatInt(threshold, 10) {
		t.Errorf("startup inventory must be INFO and name the test threshold %d: %s", threshold, inventory)
	}
	var listed []struct {
		Table string `json:"table"`
		Age   *int64 `json:"age"`
	}
	if err := json.Unmarshal([]byte(attributes["tables"]), &listed); err != nil {
		t.Fatalf("read the startup inventory's tables and ages: %v: %s", err, inventory)
	}
	seen := map[string]bool{}
	for _, table := range listed {
		if seen[table.Table] {
			t.Errorf("startup inventory names HNSW table %s more than once: %s", table.Table, inventory)
		}
		seen[table.Table] = true
		catalog, ok := want[table.Table]
		if !ok {
			t.Errorf("startup inventory includes non-HNSW table %q, absent from the catalog class: %s", table.Table, inventory)
			continue
		}
		if table.Age == nil {
			t.Errorf("startup inventory omits HNSW table %s's age: %s", table.Table, inventory)
			continue
		}
		// Startup writes can advance xids, and the freeze can change relfrozenxid. Read the
		// upper bound from the captured xid, not from the table the pass may have frozen.
		var ageAfter int64
		if err := database.Pool.QueryRow(ctx, `select pg_catalog.age($1::xid)::bigint`, catalog.frozenXID).Scan(&ageAfter); err != nil {
			t.Fatalf("read the post-inventory age of %s's captured relfrozenxid: %v", table.Table, err)
		}
		if *table.Age < catalog.ageBefore || *table.Age > ageAfter {
			t.Errorf("startup inventory gives %s age=%d, want within catalog interval [%d, %d] for relfrozenxid %s: %s",
				table.Table, *table.Age, catalog.ageBefore, ageAfter, catalog.frozenXID, inventory)
		}
		if table.Table == below && *table.Age >= threshold {
			t.Errorf("young HNSW fixture reached age=%d at startup, want below threshold %d: %s", *table.Age, threshold, inventory)
		}
	}
	for name, catalog := range want {
		if !seen[name] {
			t.Errorf("startup inventory omits catalog HNSW table %s and its age (at least %d): %s", name, catalog.ageBefore, inventory)
		}
	}

	// The inventory marks the end of the first pass. Stop the process before reading the final
	// log so an hourly second pass cannot race the assertions, even on a stalled test runner.
	process.Terminate(t)
	process.WaitExit(t, "the startup inventory was read and SIGTERM was sent")
	inventoryLines, aboveRuns := 0, 0
	for _, line := range process.logLines() {
		fields := logAttributes(line)
		switch fields["msg"] {
		case inventoryMessage:
			inventoryLines++
		case runMessage:
			switch fields["table"] {
			case above:
				aboveRuns++
			case below:
				t.Errorf("below-threshold HNSW table %s got a vacuum run line; it belongs only in the startup inventory: %s", below, line)
			case plain:
				t.Errorf("non-HNSW table %s got a vacuum run line: %s", plain, line)
			}
		}
	}
	if inventoryLines != 1 {
		t.Errorf("want one startup HNSW inventory line, got %d:\n%s", inventoryLines, process.Output.String())
	}
	if aboveRuns == 0 {
		t.Errorf("above-threshold HNSW table %s got no vacuum run line; the startup inventory is not a run line:\n%s", above, process.Output.String())
	}
}
