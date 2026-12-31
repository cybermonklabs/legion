package store

// Scratch evidence for INFRA-10310 (not for merge): what planning of Store.LeftPods searches, and what EXPLAIN reports
// as planning's buffers for a reused and for a re-planned run.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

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

func scratchLeftPodsSQL(t *testing.T, dsn string) string {
	t.Helper()
	meter := pgplan.New(t, "claims")
	st := meteredStore(t, dsn, meter)
	if _, err := st.LeftPods(context.Background(), "legion", "legion", []string{"done"}); err != nil {
		t.Fatal(err)
	}
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("LeftPods sent %d statements that read claims", len(statements))
	}
	return statements[0].SQL
}

func scratchLiterals(sql string) string {
	return strings.NewReplacer("$1", "'legion'::text", "$2", "'{done}'::text[]", "$3", "'legion'::text").Replace(sql)
}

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
	var planning bytes.Buffer
	if err := json.Compact(&planning, top[0]["Planning"]); err != nil {
		t.Fatalf("%s: compact Planning: %v", label, err)
	}
	t.Logf("EVIDENCE %s: claims index searches counted %d, plan reports %v; per index %s; Planning %s; Planning Time %s",
		label, scratchSum(after)-scratchSum(before), planned, scratchDelta(before, after), planning.String(), top[0]["Planning Time"])
}

func scratchExec(t *testing.T, ctx context.Context, tx pgx.Tx, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := tx.Exec(ctx, s, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestScratchReplanEvidence(t *testing.T) {
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
	seedDatabase(t, dsn, pgplan.ClaimsFixture, planSeed)
	sealer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, sealer, "claims")
	sealer.Close()
	sql := scratchLeftPodsSQL(t, dsn)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	scratchExec(t, ctx, tx, "set local stats_fetch_consistency = none", "set local max_parallel_workers_per_gather = 0")
	for _, mergejoin := range []string{"on", "off", "on"} {
		scratchExec(t, ctx, tx, "set local enable_mergejoin = "+mergejoin)
		before := scratchIndexScans(t, ctx, tx)
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+scratchLiterals(sql), pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		t.Logf("EVIDENCE one plan of the custom form with enable_mergejoin = %s: claims index searches %s", mergejoin, scratchDelta(before, scratchIndexScans(t, ctx, tx)))
	}
	scratchExec(t, ctx, tx, "set local enable_mergejoin = on",
		"prepare scratch_custom as "+scratchLiterals(sql), "prepare scratch_generic as "+sql)
	custom, generic := "execute scratch_custom", "execute scratch_generic('legion', '{done}', 'legion')"
	scratchExec(t, ctx, tx, "explain (format json) "+custom)
	scratchWindow(t, ctx, tx, "custom, reused plan", custom)
	scratchExec(t, ctx, tx, "discard plans")
	scratchWindow(t, ctx, tx, "custom, planned again in the run (after discard plans)", custom)
	scratchWindow(t, ctx, tx, "custom, the next run (reused)", custom)
	scratchExec(t, ctx, tx, "set local plan_cache_mode = force_generic_plan", "explain (format json) "+generic)
	scratchWindow(t, ctx, tx, "generic, reused plan", generic)
	scratchExec(t, ctx, tx, "discard plans")
	scratchWindow(t, ctx, tx, "generic, planned again in the run (after discard plans)", generic)
	scratchWindow(t, ctx, tx, "generic, the next run (reused)", generic)
}
