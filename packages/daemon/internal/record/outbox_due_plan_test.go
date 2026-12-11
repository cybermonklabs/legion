package record

import (
	"context"
	"fmt"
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
