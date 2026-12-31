package store

// Scratch evidence for INFRA-10310 (not for merge): why the claims meter's measured run of Store.LeftPods
// plans again and searches a claims index inside the measured window.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type scratchRecording struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (r *scratchRecording) Errorf(format string, args ...any) {
	r.mu.Lock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
	r.mu.Unlock()
	r.TB.Logf("METER ERROR: "+format, args...)
}

type scratchSQLKey struct{}

type scratchTracer struct {
	meter *pgplan.Meter
	mu    sync.Mutex
	sent  []string
	after func(ctx context.Context, sql string)
}

func (w *scratchTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = w.meter.TraceQueryStart(ctx, conn, data)
	return context.WithValue(ctx, scratchSQLKey{}, data.SQL)
}

func (w *scratchTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	w.meter.TraceQueryEnd(ctx, conn, data)
	sql, _ := ctx.Value(scratchSQLKey{}).(string)
	w.mu.Lock()
	w.sent = append(w.sent, sql)
	w.mu.Unlock()
	if w.after != nil {
		w.after(ctx, sql)
	}
}

func scratchQueryRows(t *testing.T, ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, label, sql string, args ...any) {
	t.Helper()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	defer rows.Close()
	names := []string{}
	for _, f := range rows.FieldDescriptions() {
		names = append(names, f.Name)
	}
	t.Logf("EVIDENCE %s: columns %v", label, names)
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		t.Logf("EVIDENCE %s: %v", label, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func scratchIndexScans(t *testing.T, ctx context.Context, tx pgx.Tx) map[string]int64 {
	t.Helper()
	if _, err := tx.Exec(ctx, "select pg_stat_clear_snapshot()", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select c.relname::text, pg_stat_get_xact_numscans(i.indexrelid)
		from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = 'claims'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for rows.Next() {
		var name string
		var n int64
		if err := rows.Scan(&name, &n); err != nil {
			t.Fatal(err)
		}
		got[name] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func scratchDelta(before, after map[string]int64) string {
	var parts []string
	for name, n := range after {
		if d := n - before[name]; d != 0 {
			parts = append(parts, fmt.Sprintf("%s+%d", name, d))
		}
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

func scratchSum(m map[string]int64) int64 {
	var s int64
	for _, n := range m {
		s += n
	}
	return s
}

func scratchLeftPodsSQL(t *testing.T, dsn string) (string, []any) {
	t.Helper()
	meter := pgplan.New(&scratchRecording{TB: t}, "claims")
	st := meteredStore(t, dsn, meter)
	if _, err := st.LeftPods(context.Background(), "legion", "legion", []string{"done"}); err != nil {
		t.Fatal(err)
	}
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("LeftPods sent %d statements that read claims", len(statements))
	}
	return statements[0].SQL, statements[0].Args
}

func scratchLiterals(sql string) string {
	return strings.NewReplacer("$1", "'legion'::text", "$2", "'{done}'::text[]", "$3", "'legion'::text").Replace(sql)
}

// window runs the meter's measured window by hand on a prepared statement: counters, explain analyze, counters.
func scratchWindow(t *testing.T, ctx context.Context, tx pgx.Tx, label, execute string) {
	t.Helper()
	before := scratchIndexScans(t, ctx, tx)
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
		t.Fatalf("%s: explain analyze: %v", label, err)
	}
	after := scratchIndexScans(t, ctx, tx)
	var top []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || len(top) != 1 {
		t.Fatalf("%s: decode: %v", label, err)
	}
	var planned float64
	for _, node := range pgplan.Nodes(t, top[0]["Plan"]) {
		if _, ok := before[node.Index]; ok {
			planned += node.IndexSearches
		}
	}
	keys := []string{}
	for k := range top[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	t.Logf("EVIDENCE %s: claims index searches counted %d, plan reports %v; per index %s; top keys %v; Planning %s; Planning Time %s",
		label, scratchSum(after)-scratchSum(before), planned, scratchDelta(before, after), keys, top[0]["Planning"], top[0]["Planning Time"])
}

func TestScratchReplanEvidence(t *testing.T) {
	ctx := context.Background()
	scratchQueryRows(t, ctx, mustPool(t, migratedStoreTemplate.Clone(t, "legion_store_scratch")), "settings",
		`select name, setting from pg_settings where name in ('server_version', 'autovacuum', 'autovacuum_naptime',
			'autovacuum_vacuum_insert_threshold', 'autovacuum_vacuum_insert_scale_factor', 'autovacuum_analyze_threshold',
			'autovacuum_analyze_scale_factor', 'autovacuum_max_workers') order by name`)

	t.Run("real autovacuum", func(t *testing.T) {
		dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
		seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed)
		seal := mustPool(t, dsn)
		pgplan.Seal(t, seal, "claims")
		start := time.Now()
		stats := `select relname, n_live_tup, n_ins_since_vacuum, n_mod_since_analyze, vacuum_count, autovacuum_count,
			analyze_count, autoanalyze_count, coalesce(last_autovacuum::text, '-') as last_autovacuum, now()::text as now
			from pg_stat_user_tables where relname in ('issues', 'claims', 'retro_lifecycles', 'production_checks') order by relname`
		scratchQueryRows(t, ctx, seal, "stats after the seal", stats)
		scratchQueryRows(t, ctx, seal, "pg_class after the seal",
			`select relname, reltuples, relpages, relallvisible from pg_class
			where relname in ('issues', 'claims', 'retro_lifecycles', 'production_checks') order by relname`)
		sql, _ := scratchLeftPodsSQL(t, dsn)
		literal := scratchLiterals(sql)
		pool := mustPool(t, dsn)
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, s := range []string{"set local stats_fetch_consistency = none", "set local max_parallel_workers_per_gather = 0",
			"prepare scratch_custom as " + literal} {
			if _, err := tx.Exec(ctx, s, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
		fill := func(label string) {
			before := scratchIndexScans(t, ctx, tx)
			if _, err := tx.Exec(ctx, "explain (format json) execute scratch_custom", pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			t.Logf("EVIDENCE %s: claims index searches during the plan-only explain: %s", label, scratchDelta(before, scratchIndexScans(t, ctx, tx)))
		}
		fill("fill 1 (first plan)")
		scratchWindow(t, ctx, tx, "control window right after fill 1", "execute scratch_custom")
		var count0 int64
		if err := seal.QueryRow(ctx, "select autovacuum_count from pg_stat_user_tables where relname = 'issues'").Scan(&count0); err != nil {
			t.Fatal(err)
		}
		t.Logf("EVIDENCE autovacuum_count of issues before the wait: %d", count0)
		var waited time.Duration
		vacuumed := false
		for waited = 0; waited < 5*time.Minute; waited = time.Since(start) {
			var n int64
			var last string
			if err := seal.QueryRow(ctx, "select autovacuum_count, coalesce(last_autovacuum::text, '-') from pg_stat_user_tables where relname = 'issues'").Scan(&n, &last); err != nil {
				t.Fatal(err)
			}
			if n > count0 {
				t.Logf("EVIDENCE autovacuum vacuumed issues at %s (%s after the seal); autovacuum_count %d", last, time.Since(start).Round(time.Second), n)
				vacuumed = true
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !vacuumed {
			t.Logf("EVIDENCE autovacuum did not vacuum issues within %s after the seal: UNKNOWN for the real path", waited.Round(time.Second))
		}
		scratchQueryRows(t, ctx, seal, "stats after the wait", stats)
		scratchQueryRows(t, ctx, seal, "pg_class after the wait",
			`select relname, reltuples, relpages, relallvisible from pg_class
			where relname in ('issues', 'claims', 'retro_lifecycles', 'production_checks') order by relname`)
		scratchWindow(t, ctx, tx, "window 2 (after the wait, plan from fill 1)", "execute scratch_custom")
		scratchWindow(t, ctx, tx, "window 3 (right after window 2)", "execute scratch_custom")
	})

	t.Run("planning probe", func(t *testing.T) {
		dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
		seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed)
		pgplan.Seal(t, mustPool(t, dsn), "claims")
		sql, _ := scratchLeftPodsSQL(t, dsn)
		t.Logf("EVIDENCE LeftPods SQL:\n%s", sql)
		pool := mustPool(t, dsn)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, "set local stats_fetch_consistency = none", pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 3; i++ {
			before := scratchIndexScans(t, ctx, tx)
			var raw []byte
			if err := tx.QueryRow(ctx, "explain (format json) "+scratchLiterals(sql), pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			t.Logf("EVIDENCE custom planning %d: claims index searches %s", i, scratchDelta(before, scratchIndexScans(t, ctx, tx)))
			if i == 1 {
				t.Logf("EVIDENCE custom plan outline:\n%s", pgplan.Outline(t, pgplan.OnePlan(t, raw)))
			}
		}
		for _, s := range []string{"prepare scratch_generic as " + sql, "set local plan_cache_mode = force_generic_plan"} {
			if _, err := tx.Exec(ctx, s, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
		}
		for i := 1; i <= 2; i++ {
			before := scratchIndexScans(t, ctx, tx)
			if _, err := tx.Exec(ctx, "explain (format json) execute scratch_generic('legion', '{done}', 'legion')", pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			t.Logf("EVIDENCE generic plan-only explain %d (1 plans, 2 reuses): claims index searches %s", i, scratchDelta(before, scratchIndexScans(t, ctx, tx)))
		}
		if _, err := tx.Exec(ctx, "discard plans", pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		scratchWindow(t, ctx, tx, "generic window after discard plans (planned again inside)", "execute scratch_generic('legion', '{done}', 'legion')")
		scratchWindow(t, ctx, tx, "generic window after that (reused)", "execute scratch_generic('legion', '{done}', 'legion')")
	})

	for _, c := range []struct {
		name   string
		inject string
	}{
		{"meter, no injection", ""},
		{"meter, another backend vacuums issues after the custom fill", "vacuum issues"},
		{"meter, another backend vacuums issues again (nothing changes) after the custom fill", "vacuum issues; vacuum issues"},
		{"meter, another backend alters issues' reloptions after the custom fill", "alter table issues set (autovacuum_enabled = false)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
			seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed, "alter table issues set (autovacuum_enabled = false)")
			pgplan.Seal(t, mustPool(t, dsn), "claims")
			if c.inject == "vacuum issues; vacuum issues" {
				other := mustPool(t, dsn)
				if _, err := other.Exec(ctx, "vacuum issues"); err != nil {
					t.Fatal(err)
				}
				other.Close()
				c.inject = "vacuum issues"
			}
			recorded := &scratchRecording{TB: t}
			meter := pgplan.New(recorded, "claims")
			injected := 0
			tracer := &scratchTracer{meter: meter}
			tracer.after = func(ctx context.Context, sql string) {
				if c.inject == "" || injected > 0 || !strings.HasPrefix(sql, "explain (format json) execute pgplan_") || !strings.HasSuffix(sql, "_custom") {
					return
				}
				injected++
				other, err := pgxpool.New(ctx, dsn)
				if err != nil {
					t.Errorf("connect the other backend: %v", err)
					return
				}
				defer other.Close()
				if _, err := other.Exec(ctx, c.inject); err != nil {
					t.Errorf("the other backend's %s: %v", c.inject, err)
				}
			}
			st := meteredStore(t, dsn, tracer)
			if _, err := st.LeftPods(ctx, "legion", "legion", []string{"done"}); err != nil {
				t.Fatal(err)
			}
			analyzed := 0
			for _, sql := range tracer.sent {
				if strings.HasPrefix(sql, "explain (analyze") {
					analyzed++
				}
			}
			t.Logf("EVIDENCE %s: injected %d, analyzed runs %d, meter errors %d: %q", c.name, injected, analyzed, len(recorded.errs), recorded.errs)
		})
	}
}

func mustPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
