package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// TestHeldTodoWakeReadsOnlyItsProjectsHeldRows holds HeldTodoWake's read to its own project's held
// rows whatever the planner's statistics. Every project's held wakes share one next_at
// (TodoHeldAt), so a plan that starts from outbox_due's next_at equality walks every project's held
// rows, and one that starts from outbox_project_kind walks every controller notice of the project.
// The fixture makes both walks long and grows both tenfold: the other projects' held rows all sit
// before this project's in id order, and this project has as many publishable todo notices. Only
// an index that leads with project and holds the todo notices alone answers in a constant number
// of rows.
func TestHeldTodoWakeReadsOnlyItsProjectsHeldRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	todo, err := NewOutboxRow("LEGION-1", ControllerNotice{Kind: TodoNotice}, TodoHeldAt)
	must(t, err)
	growth := map[pgplan.Form][]pgplan.OutboxGrowth{}
	inserted := 0
	for _, n := range []int{5000, 50000} {
		seedHeldFixture(ctx, t, st,
			heldFixtureStatement{`delete from outbox where issue = 'LEGION-1'`, nil},
			heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				select 'controller_notice', 'OTHR' || i || '-1', $1, 0, $2, '' from generate_series($3::int + 1, $4::int) i`,
				[]any{todo.Payload, TodoHeldAt, inserted, n}},
			heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				select 'controller_notice', 'LEGION-' || (100000 + i), $1, 0, now() - interval '1 hour', '' from generate_series($2::int + 1, $3::int) i`,
				[]any{todo.Payload, inserted, n}},
			heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('controller_notice', 'LEGION-1', $1, 0, $2, '')`, []any{todo.Payload, TodoHeldAt}},
			heldFixtureStatement{`analyze outbox`, nil})
		inserted = n
		meter := pgplan.New(t, "outbox")
		inTx(t, st, func(tx pgx.Tx) {
			row, covered, err := HeldTodoWake(ctx, meter.Tx(tx), "LEGION")
			must(t, err)
			if row.Issue != "LEGION-1" || !covered {
				t.Fatalf("held wake = %+v, covered=%t; want LEGION-1, covered", row, covered)
			}
		})
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("captured %d statements, want one", len(statements))
		}
		for _, measured := range statements[0].Measured {
			nodes := pgplan.Nodes(t, measured.Plan)
			outboxReads := 0
			for _, node := range nodes {
				if node.Relation == "outbox" {
					outboxReads++
				}
				if node.Relation == "outbox" && (node.Type == "Seq Scan" || node.Type == "Parallel Seq Scan") {
					t.Errorf("%s plan scans outbox whole", measured.Form)
				}
			}
			if outboxReads != 1 {
				t.Errorf("%s plan has %d outbox reads; want only the locked held-row read", measured.Form, outboxReads)
			}
			blocks := pgplan.SharedBlocks(t, measured.Plan)
			growth[measured.Form] = append(growth[measured.Form], pgplan.OutboxGrowth{
				Read: measured.RowsRead, Returned: int64(nodes[0].Rows * nodes[0].Loops), Blocks: blocks.Hit + blocks.Read})
			t.Logf("held=%d notices=%d form=%s rows_read=%d blocks=%d\n%s", n, n, measured.Form, measured.RowsRead,
				blocks.Hit+blocks.Read, pgplan.Outline(t, measured.Plan))
		}
	}
	for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
		g := growth[form]
		if len(g) != 2 {
			t.Errorf("%s: measured %d sizes, want two", form, len(g))
			continue
		}
		pgplan.RequireOutboxGrowth(t, "HeldTodoWake "+form.String(), g[0], g[1])
	}
}

// TestHeldTodoWakeDoesNotStartFromTheSharedHeldMoment holds the held read off outbox_due under the
// statistics that choose it: statistics in which every value of next_at is a most common value, so
// the planner believes no row stands at TodoHeldAt and outbox_due (next_at, id) answers next_at =
// TodoHeldAt in id order for nothing. Production holds such statistics whenever held rows come
// after the last analyze, and a plan that starts from outbox_due's next_at equality then reads
// every project's held rows.
//
// Here they come after it, so the plan depends on no sample. The analyze reads all 24,000 rows (a
// sample of 300 times the default statistics target, 100, is the whole table) and finds two due
// moments in physical order, at frequencies 7/8 and 1/8: exact in a float4, so their sum is 1 and
// the estimate for any other moment is zero, and the correlation is 1. Autovacuum is off for the
// table, so no analyze follows. Then come two thousand held wakes of other projects, this project's
// publishable todo notice and its held wake, in that id order. The test refuses any plan that reads
// outbox through outbox_due.
func TestHeldTodoWakeDoesNotStartFromTheSharedHeldMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	todo, err := NewOutboxRow("LEGION-1", ControllerNotice{Kind: TodoNotice}, TodoHeldAt)
	must(t, err)
	due := time.Now().UTC().Add(-time.Hour)
	seedHeldFixture(ctx, t, st,
		heldFixtureStatement{`alter table outbox set (autovacuum_enabled = false)`, nil},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select case when i % 10 = 0 then 'notice' else 'dispatch_message' end,
				(case when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100)::text end) || '-' || i, '{}'::jsonb, 0,
				case when i <= 21000 then $1::timestamptz else $1::timestamptz + interval '2 hours' end, ''
			from generate_series(1, 24000) i`, []any{due}},
		heldFixtureStatement{`analyze outbox`, nil},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'controller_notice', 'OTHR' || i || '-1', $1, 0, $2, '' from generate_series(1, 2000) i`,
			[]any{todo.Payload, TodoHeldAt}},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', 'LEGION-2', $1, 0, $2, '')`, []any{todo.Payload, due}},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', 'LEGION-1', $1, 0, $2, '')`, []any{todo.Payload, TodoHeldAt}})
	var common string
	must(t, st.Pool().QueryRow(ctx, `select concat_ws(' ', n_distinct, most_common_freqs, correlation, histogram_bounds)
		from pg_stats where tablename = 'outbox' and attname = 'next_at'`).Scan(&common))
	if common != "2 {0.875,0.125} 1" {
		t.Fatalf("next_at statistics are %q, want two most common values at 7/8 and 1/8 with correlation 1", common)
	}
	meter := pgplan.New(t, "outbox")
	inTx(t, st, func(tx pgx.Tx) {
		row, covered, err := HeldTodoWake(ctx, meter.Tx(tx), "LEGION")
		must(t, err)
		if row.Issue != "LEGION-1" || !covered {
			t.Fatalf("held wake = %+v, covered=%t; want LEGION-1, covered", row, covered)
		}
	})
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("captured %d statements, want one", len(statements))
	}
	for _, measured := range statements[0].Measured {
		for _, node := range pgplan.Nodes(t, measured.Plan) {
			if node.Relation == "outbox" && node.Index == "outbox_due" {
				t.Errorf("%s plan reads outbox through outbox_due (%s), whose next_at every project's held rows share",
					measured.Form, node.IndexCond)
			}
		}
		t.Logf("form=%s rows_read=%d\n%s", measured.Form, measured.RowsRead, pgplan.Outline(t, measured.Plan))
	}
}

// heldFixtureStatement is one statement of a held-wake fixture: pgx sends a parameterized
// statement alone, so each runs in its own Exec.
type heldFixtureStatement struct {
	sql  string
	args []any
}

func seedHeldFixture(ctx context.Context, t *testing.T, st *store.Store, statements ...heldFixtureStatement) {
	t.Helper()
	for _, s := range statements {
		if _, err := st.Pool().Exec(ctx, s.sql, s.args...); err != nil {
			t.Fatalf("seed %q: %v", s.sql, err)
		}
	}
}
