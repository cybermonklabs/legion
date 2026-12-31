package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An automatic VACUUM of search_items finishes, although a step comes to the bm25 index while it works
// there and the index has segments to join. A setting of pg_textsearch keeps the VACUUM at the
// index's lock for four seconds at a time, longer than deadlock_timeout. No step comes later, since one
// whose look falls just before the VACUUM's next request for the lock would end it.
//
// Negative control: where a step waits for the index's lock, PostgreSQL ends the VACUUM ("canceling
// autovacuum task" in its log), and the step joins.
//
//nolint:paralleltest // it needs the server that starts automatic VACUUMs every second, one test at a time.
func TestASearchIndexStepLetsAnAutomaticVacuumFinish(t *testing.T) {
	const index, pauseSetting = "search_items_bm25_message", "pg_textsearch.debug_segment_graph_snapshot_pause_ms"
	ctx := testwait.ReadingContext(t)
	database := storetest.Open(t)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
	}
	var settable bool
	if err := conn.QueryRow(ctx, `select has_parameter_privilege('`+pauseSetting+`', 'SET')`).Scan(&settable); err != nil {
		t.Fatal(err)
	}
	if !settable {
		testdb.SkipOutsideCI(t, "the test login may not set "+pauseSetting+", which takes a superuser or a grant")
	}
	exec(`do $$ declare other regclass; begin
		for other in select i.indexrelid from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
			where i.indrelid = 'search_items'::regclass and a.amname = 'bm25' and c.relname <> '` + index + `'
		loop execute format('drop index %s', other); end loop; end $$`)
	exec(`alter index ` + index + ` set (compaction = 'manual')`)
	for n := range 9 {
		exec(`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('message', $1, now(), 'message', $1, 'alpha beta', to_tsvector('english', 'alpha beta'))`, fmt.Sprintf("vacuumed-%d", n))
		exec(`select bm25_spill_index('` + index + `')`)
	}
	exec(`alter index ` + index + ` reset (compaction)`)
	exec(`do $$ begin execute format('alter database %I set ` + pauseSetting + ` = 4000', current_database()); end $$`)
	finished := func() (count int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select coalesce(pg_stat_get_autovacuum_count('search_items'::regclass), 0)`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// The template of storetest.Open turns automatic VACUUMs of search_items off.
	exec(`alter table search_items set (autovacuum_enabled = true, autovacuum_vacuum_threshold = 0, autovacuum_vacuum_scale_factor = 0)`)
	exec(`delete from search_items where id = 'vacuumed-0'`)
	exec(`select pg_stat_force_next_flush()`)
	exec(`select 1`)

	autovacuum := lazyText(func() (state string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select format('autovacuum is %s and looks every %s; the table has the options %s, %s dead rows and %s finished automatic VACUUMs',
			current_setting('autovacuum'), current_setting('autovacuum_naptime'), c.reloptions, pg_stat_get_dead_tuples(c.oid), pg_stat_get_autovacuum_count(c.oid))
			from pg_class c where c.oid = 'search_items'::regclass`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	})
	before := finished()
	var pid int32
	testwait.Until(t, "an automatic VACUUM to hold the lock of "+index, func() (lazyText, bool) {
		err := database.Pool.QueryRow(ctx, `select a.pid from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.backend_type = 'autovacuum worker' and l.locktype = 'object' and l.classid = 'pg_am'::regclass
			  and l.objid = $1::text::regclass and l.granted and l.database = (select oid from pg_database where datname = current_database())
			limit 1`, index).Scan(&pid)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return autovacuum, err == nil
	})
	if step, err := database.CompactSearchIndex(ctx, index); !errors.Is(err, store.ErrSearchIndexStepBesideVacuum) || step.Ran {
		t.Errorf("beside the VACUUM the step answers %+v, %v, want %v", step, err, store.ErrSearchIndexStepBesideVacuum)
	}
	testwait.Eventually(t, "the VACUUM to be done with the table", func() bool {
		var works bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_progress_vacuum where pid = $1 and relid = 'search_items'::regclass)`, pid).Scan(&works); err != nil {
			t.Fatal(err)
		}
		return !works
	})
	if after := finished(); after != before+1 {
		t.Errorf("%d automatic VACUUMs have finished after %d before the step; want the one beside it", after, before)
	}
}
