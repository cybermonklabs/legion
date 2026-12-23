package record

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// A lane lists one batch at a time until none remain (dueRowsOfIssueSQL). Over 1,000 issues with
// starts awaiting slots, plus rows backing off and rows due, ten lists on one connection use a
// generic plan at least once. That plan reads the requested issue through outbox_issue.
func TestTheListOfOneIssuesDueRowsReusesAGenericPlanThatReadsByItsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'supervise', 'LEGION-' || n,
			jsonb_build_object('op', 'start', 'role', 'implementer', 'needsSlot', 'true', 'phase', 'implementing', 'task', 't'),
			0, now() - interval '1 hour', ''
		from generate_series(1, 1000) as n
		union all
		select 'dispatch_status', 'LEGION-' || n, '{"status":"testing","observedStatus":"in_progress"}', 3,
			now() + interval '10 minutes', 'retry'
		from generate_series(1001, 1500) as n
		union all
		select 'notice', 'LEGION-' || n, '{"role":"architect"}', 0, now() - interval '1 minute', ''
		from generate_series(1, 2000, 40) as n`); err != nil {
		t.Fatalf("seed the outbox: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `analyze outbox`); err != nil {
		t.Fatalf("analyze outbox: %v", err)
	}
	records := NewStore()
	now := time.Now().UTC()
	issue := func(i int) string { return fmt.Sprintf("LEGION-%d", 1+i*37) }
	inTx(t, st, func(tx pgx.Tx) {
		// A clone plans generically from the first run (testdb.GenericPlans), and what this test
		// reads is the choice Postgres makes itself, so its lists run under that choice, auto.
		if _, err := tx.Exec(ctx, "set local plan_cache_mode = auto"); err != nil {
			t.Fatalf("leave the choice of plan to Postgres: %v", err)
		}
		for i := range 10 {
			if _, err := records.DueRows(ctx, tx, "LEGION", issue(i), nil, now); err != nil {
				t.Fatalf("DueRows(%s): %v", issue(i), err)
			}
		}
		var generic, custom int64
		if err := tx.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements
			where statement = $1`, string(dueRowsOfIssueSQL)).Scan(&generic, &custom); err != nil {
			t.Fatalf("read the prepared list of due rows: %v", err)
		}
		if generic == 0 {
			t.Errorf("ten lists of one issue's due rows took %d custom plans and no generic plan: each list is planned again", custom)
		}
		meter := pgplan.New(t, "outbox")
		if _, err := records.DueRows(ctx, meter.Tx(tx), "LEGION", issue(3), nil, now); err != nil {
			t.Fatalf("measure DueRows(%s): %v", issue(3), err)
		}
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("meter measured %d statements; want one", len(statements))
		}
		found := false
		for _, measured := range statements[0].Measured {
			if measured.Form != pgplan.Generic {
				continue
			}
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "outbox") {
				if scan.Index == "outbox_issue" && strings.Contains(scan.IndexCond, "issue = $") {
					found = true
				}
			}
			if !found {
				t.Errorf("generic plan does not read outbox_issue by issue:\n%s", pgplan.Outline(t, measured.Plan))
			}
		}
		if !found {
			t.Error("no generic plan reads outbox_issue by issue")
		}
	})
}

// The state lane's list of due rows reads its head alone (stateHeadSQL), however many state rows
// are queued behind it. Over a head transaction of 3 state rows, 20,000 state rows queued behind
// it in 20 transactions of 1,000 and 300 rows of the project's other issues, the list answers the
// head and, in each plan form, reads its one entry of outbox_state_seq_unique and runs within
// 50 ms. The read of the rows that committed with the head (StateRowsAfter) answers the head
// transaction's two other rows in sequence order and reads only their two entries of
// outbox_state_tx, whatever the later transactions queued.
func TestTheStateLanesListReadsOnlyItsHeadOverABacklog(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	queued := now.Add(-time.Minute)
	const (
		project             = "LEGION"
		headRows            = 3
		backlogTransactions = 20
		perTransaction      = 1000
		totalRows           = headRows + backlogTransactions*perTransaction
	)
	inTx(t, st, func(tx pgx.Tx) {
		for range headRows {
			must(t, records.Enqueue(ctx, tx, stateRowOf(t, project, OutboxKindStateChange, queued)))
		}
	})
	backlog := stateRowOf(t, project, OutboxKindStateChange, queued)
	for range backlogTransactions {
		// Each statement commits on its own, so the commit trigger gives its rows the sequences
		// after the previous transaction's, and one transaction id.
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select $1::text, $2::text, $3::jsonb, 0, $4::timestamptz, '' from generate_series(1, $5::int)`,
			string(backlog.Kind), backlog.Issue, string(backlog.Payload), backlog.NextAt, perTransaction); err != nil {
			t.Fatalf("queue %d state rows behind the head: %v", perTransaction, err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'notice', 'LEGION-' || n, '{"role":"architect"}'::jsonb, 0, $1::timestamptz, '' from generate_series(1, 300) as n`, queued); err != nil {
		t.Fatalf("queue the rows of the project's other issues: %v", err)
	}
	var sequenced, last int64
	if err := st.Pool().QueryRow(ctx, `select count(*), coalesce(max(state_seq), 0) from outbox
		where issue = $1 and state_seq is not null`, project).Scan(&sequenced, &last); err != nil {
		t.Fatalf("count the state rows of %s: %v", project, err)
	}
	if sequenced != totalRows || last != totalRows {
		t.Fatalf("%s holds %d state rows with a sequence, the last at %d, want %d at sequences 1 to %d", project, sequenced, last, totalRows, totalRows)
	}
	if _, err := st.Pool().Exec(ctx, `analyze outbox`); err != nil {
		t.Fatalf("analyze outbox: %v", err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		meter := pgplan.New(t, "outbox")
		due, err := records.DueRows(ctx, meter.Tx(tx), project, project, LaneKinds(LaneState), now)
		if err != nil {
			t.Fatalf("measure the state lane's list: %v", err)
		}
		if seqs := stateSeqs(due); !slices.Equal(seqs, []int64{1}) {
			t.Fatalf("the state lane's due rows = rows at %v, want the head at 1 alone", seqs)
		}
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("meter measured %d statements of the state lane's list; want one", len(statements))
		}
		pgplan.Require(t, "Postgres.DueRows of the state lane", statements[0], "outbox",
			pgplan.Bound{Scans: []pgplan.Scan{{Index: "outbox_state_seq_unique", Key: []string{"issue"}, Rows: 1}}})
		for _, measured := range statements[0].Measured {
			t.Logf("the %s plan of the state lane's list ran in %.3f ms and read %d rows of outbox, fetching %d",
				measured.Form, measured.ExecutionTime, measured.RowsRead, measured.HeapRowsFetched)
			if measured.ExecutionTime > 50 {
				t.Errorf("the %s plan of the state lane's list ran in %.3f ms, more than 50 ms:\n%s",
					measured.Form, measured.ExecutionTime, pgplan.Outline(t, measured.Plan))
			}
		}

		meter.Reset()
		after, err := records.StateRowsAfter(ctx, meter.Tx(tx), due[0])
		if err != nil {
			t.Fatalf("measure the read of the rows that committed with the head: %v", err)
		}
		if seqs := stateSeqs(after); !slices.Equal(seqs, []int64{2, 3}) {
			t.Fatalf("the rows that committed with the head = rows at %v, want 2 and 3", seqs)
		}
		statements = meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("meter measured %d statements of the read of the head's transaction; want one", len(statements))
		}
		pgplan.Require(t, "Postgres.StateRowsAfter", statements[0], "outbox",
			pgplan.Bound{Scans: []pgplan.Scan{{Index: "outbox_state_tx", Key: []string{"issue", "state_tx"}, Range: "state_seq", Rows: 2}}})
		for _, measured := range statements[0].Measured {
			t.Logf("the %s plan of the read of the head's transaction ran in %.3f ms and read %d rows of outbox, fetching %d",
				measured.Form, measured.ExecutionTime, measured.RowsRead, measured.HeapRowsFetched)
		}
	})
}
