package record

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// DueRows is a lane's list of its issue's due rows, which the lane makes at each wake: once for
// each row it runs, once more to find none, and at the sweep's wake of every lane that still holds
// a row. pgx prepares the list's statement once on each connection, and PostgreSQL plans a prepared
// statement for its arguments five times and then takes the statement's generic plan wherever that
// plan costs no more. So the list of one issue can reuse a plan on a connection, rather than being
// planned at every call, only if its generic plan reads the outbox by the issue it names. Each
// connection warms on its own, and an invalidation or a new connection plans again.
//
// Over an outbox of 1,000 issues each holding a start that waits for its slot, beside rows backing
// off and rows due, ten lists of different issues in one transaction (one connection, one prepared
// statement) take the generic plan at least once, and that plan reads outbox through an Index Cond
// on the issue its list names.
func TestTheListOfOneIssuesDueRowsIsPlannedOnceAndReadsByItsIssue(t *testing.T) {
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
		var name string
		var generic, custom int64
		if err := tx.QueryRow(ctx, `select name, generic_plans, custom_plans from pg_prepared_statements
			where statement like 'select ' || $1 || '%' and statement like '%order by next_at, id'`,
			outboxColumns).Scan(&name, &generic, &custom); err != nil {
			t.Fatalf("read the prepared list of due rows: %v", err)
		}
		if generic == 0 {
			t.Errorf("ten lists of one issue's due rows took %d custom plans and no generic plan: each list is planned again", custom)
		}
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
			t.Fatal(err)
		}
		args := outboxDueArgs(now, "LEGION", issue(3), kindNames(nil))
		placeholders := make([]string, len(args))
		for i := range args {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		}
		rows, err := tx.Query(ctx, `explain execute `+pgx.Identifier{name}.Sanitize()+`(`+strings.Join(placeholders, ", ")+`)`,
			append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
		if err != nil {
			t.Fatalf("explain the generic plan of the list: %v", err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the generic plan of the list: %v", err)
		}
		if plan := strings.Join(lines, "\n"); !strings.Contains(plan, "Index Cond: (issue = $") {
			t.Errorf("the generic plan of the list of one issue's due rows is\n%s\nwant it to read outbox through an Index Cond on the issue", plan)
		}
	})
}
