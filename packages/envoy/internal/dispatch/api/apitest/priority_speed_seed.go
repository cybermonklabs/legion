//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var SpeedCountedTables = []string{
	"access_group_members", "artifacts", "asks", "components", "delivery_rank_issue_revisions", "events",
	"issue_component_members", "issue_components", "issue_links", "issue_resolved", "issues",
	"merge_window_repositories", "people", "priority_members", "priority_nodes", "priority_tuples",
	"project_access", "projects", "pull_request_heads",
	"workflow_merge_inclusions", "workflow_run_launches", "workflow_run_reports",
	"workflow_task_carried_heads", "workflow_task_pull_requests", "workflow_task_slots",
}

func HoldSpeedCorpusStill(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range SpeedCountedTables {
		if _, err := database.Pool.Exec(context.Background(),
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)"); err != nil {
			t.Fatalf("turn autovacuum off for %s: %v", table, err)
		}
	}
}

func SettleSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	HoldSpeedCorpusStill(t, database)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (analyze, index_cleanup on, disable_page_skipping on)"); err != nil {
		t.Fatalf("vacuum and analyze the corpus: %v", err)
	}
	vacuums := 1
	testwait.Until(t, "an index-only scan of each table the counts read to read no row from the heap, and none of their rows dead", func() (string, bool) {
		unsettled, reading := unsettledSpeedRelations(t, database)
		if len(unsettled) == 0 {
			return reading, true
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (index_cleanup on, disable_page_skipping on) "+strings.Join(unsettled, ", ")); err != nil {
			t.Fatalf("vacuum %s again: %v", strings.Join(unsettled, ", "), err)
		}
		vacuums++
		return reading, false
	})
	t.Logf("the tables the counts read settled after %d vacuums", vacuums)
}

const speedCountedRelations = `
	select counted.tablename, c.oid::regclass::text, c.relkind = 't',
		coalesce(c.reloptions @> array['autovacuum_enabled=false'], false),
		c.relpages, c.relallvisible, coalesce(s.n_dead_tup, 0)
	from unnest($1::text[]) counted(tablename)
	join pg_class h on h.oid = counted.tablename::regclass
	join pg_class c on c.oid in (h.oid, h.reltoastrelid)
	left join pg_stat_all_tables s on s.relid = c.oid
	order by counted.tablename, c.oid`

func unsettledSpeedRelations(t *testing.T, database *store.Store) ([]string, string) {
	t.Helper()
	type relationState struct {
		Table, Name    string
		Toast, Off     bool
		Pages, Visible int
		Dead           int64
	}
	rows, err := database.Pool.Query(context.Background(), speedCountedRelations, SpeedCountedTables)
	if err != nil {
		t.Fatalf("read the state of the tables the counts read: %v", err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relationState])
	if err != nil {
		t.Fatalf("read the state of the tables the counts read: %v", err)
	}
	unsettled, readings := []string{}, []string{}
	for _, relation := range states {
		if !relation.Off {
			t.Fatalf("autovacuum is on for %s, which holdSpeedCorpusStill turns off", relation.Name)
		}
		var reading string
		if relation.Toast {
			if relation.Visible != relation.Pages || relation.Dead != 0 {
				reading = fmt.Sprintf("%s: %d of %d pages all-visible, %d rows dead", relation.Name, relation.Visible, relation.Pages, relation.Dead)
			}
		} else {
			scan, fetches := SpeedHeapFetches(t, database, relation.Name)
			if scan != "Index Only Scan" {
				t.Fatalf("a count of every row of %s reads it by a %s, so no index-only scan says whether its pages are all-visible", relation.Name, scan)
			}
			if fetches != 0 || relation.Dead != 0 {
				reading = fmt.Sprintf("%s: %.0f heap fetches, %d rows dead", relation.Name, fetches, relation.Dead)
			}
		}
		if reading == "" {
			continue
		}
		readings = append(readings, reading)
		if !slices.Contains(unsettled, relation.Table) {
			unsettled = append(unsettled, relation.Table)
		}
	}
	return unsettled, strings.Join(readings, "; ")
}

func SpeedHeapFetches(t *testing.T, database *store.Store, relation string) (string, float64) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the count of %s: %v", relation, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off", "set local max_parallel_workers_per_gather = 0"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s to count %s: %v", setting, relation, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) select count(*) from "+relation).Scan(&raw); err != nil {
		t.Fatalf("count the rows of %s: %v", relation, err)
	}
	var plans []struct {
		Plan AnalyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of the count of %s: %d plans, %v", relation, len(plans), err)
	}
	scan := plans[0].Plan
	for len(scan.Plans) > 0 {
		scan = scan.Plans[0]
	}
	return scan.NodeType, scan.HeapFetches
}
