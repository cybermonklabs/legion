package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// TestExpediteDueIndexReadsStayFlatAsProjectGrows holds ExpeditePauseStopRowsTx's custom plan,
// one of Verification v10's excepted forms, to that form's rule: it reads outbox by an index scan
// bounded by the rows' due time, with no Seq Scan and no bitmap heap scan, and its reads stay flat
// (pgplan.RequireOutboxGrowth) when the project's outbox grows tenfold. The bounded scan may be
// outbox_due's (next_at > $4) or outbox_project_kind_due's: pause_stop rows name the supervise kind
// as a literal, so that partial index's (project, kind, next_at) holds the whole filter.
func TestExpediteDueIndexReadsStayFlatAsProjectGrows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	var growth []pgplan.OutboxGrowth
	for _, count := range []int{5000, 50000} {
		template := migratedStoreTemplate.Clone(t, "outbox_due_flat")
		seed, err := pgxpool.New(ctx, template)
		if err != nil {
			t.Fatal(err)
		}
		_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'supervise', 'LEGION-' || (i + 1), '{"op":"pause_stop","role":"implementer"}'::jsonb, 0,
			$1::timestamptz - interval '1 hour', '' from generate_series(1, $2::int) i`, now, count-1)
		if err == nil {
			_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', 'LEGION-1', '{"op":"pause_stop","role":"implementer"}', 0, $1::timestamptz + interval '1 hour', '')`, now)
		}
		var actual int
		if err == nil {
			err = seed.QueryRow(ctx, `select count(*) from outbox where project = 'LEGION'`).Scan(&actual)
		}
		if err == nil && actual != count {
			err = fmt.Errorf("project outbox rows = %d, want %d", actual, count)
		}
		if err == nil {
			_, err = seed.Exec(ctx, `analyze outbox`)
		}
		seed.Close()
		if err != nil {
			t.Fatal(err)
		}
		meter := pgplan.New(t, "outbox", writesOnCopiesOf(template))
		st := meteredStore(t, pgplan.Copy(t, template), meter)
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			keys, err := ExpeditePauseStopRowsTx(ctx, tx, "LEGION", "LEGION-1", claim.RoleImplementer, now)
			if err == nil && (len(keys) != 1 || keys[0] != "LEGION-1") {
				return fmt.Errorf("expedited keys = %v, want LEGION-1", keys)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("captured %d statements, want one", len(statements))
		}
		found := false
		for _, measured := range statements[0].Measured {
			if measured.Form != pgplan.Custom {
				continue
			}
			found = true
			var dueIndex bool
			for _, node := range pgplan.Nodes(t, measured.Plan) {
				if node.Relation != "outbox" {
					continue
				}
				if node.Type == "Seq Scan" || node.Type == "Parallel Seq Scan" || node.Type == "Bitmap Heap Scan" {
					t.Errorf("custom plan scans outbox with %s", node.Type)
				}
				if node.Type != "Index Scan" && node.Type != "Index Only Scan" {
					continue
				}
				dueBound := strings.Contains(node.IndexCond, "next_at >")
				if dueBound && (node.Index == "outbox_due" || (node.Index == "outbox_project_kind_due" && strings.Contains(node.IndexCond, "project ="))) {
					dueIndex = true
				}
			}
			if !dueIndex || measured.RowsRead == 0 {
				t.Fatalf("custom plan read no due-time-bounded index: rows=%d\n%s", measured.RowsRead, pgplan.Outline(t, measured.Plan))
			}
			nodes := pgplan.Nodes(t, measured.Plan)
			blocks := pgplan.SharedBlocks(t, measured.Plan)
			growth = append(growth, pgplan.OutboxGrowth{Read: measured.RowsRead, Returned: int64(nodes[0].Rows * nodes[0].Loops), Blocks: blocks.Hit + blocks.Read})
			t.Logf("project_outbox_rows=%d custom_outbox_rows_read=%d returned=%d blocks=%d\n%s", actual, measured.RowsRead, int64(nodes[0].Rows*nodes[0].Loops), blocks.Hit+blocks.Read, pgplan.Outline(t, measured.Plan))
		}
		if !found {
			t.Fatal("custom plan missing")
		}
	}
	if len(growth) != 2 {
		t.Fatalf("measured %d sizes, want two", len(growth))
	}
	pgplan.RequireOutboxGrowth(t, "ExpeditePauseStopRowsTx custom", growth[0], growth[1])
}
