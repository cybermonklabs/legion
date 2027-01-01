package issues

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestTimelineOptionalSignReadsShareDeadline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		const originalTimeout = "7s"
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(7*time.Second)); err != nil {
			return err
		}
		answer := issueTimeline{IssueKey: "BUDGET-1"}
		var first int
		var secondErr error
		start := time.Now()
		complete, err := answer.readOptionalTimeline(ctx, tx, start.Add(issueTimelineOptionalBudget), func(q store.Queryer) error {
			rows, err := q.Query(ctx, `select 1 from pg_sleep(0.65)`)
			if err != nil {
				return err
			}
			first, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
			if err != nil {
				return err
			}
			var second int
			secondErr = q.QueryRow(ctx, `select 2 from pg_sleep(0.65)`).Scan(&second)
			return secondErr
		})
		if err != nil {
			return err
		}
		elapsed := time.Since(start)
		t.Logf("two optional sign reads finished in %s, second read error: %v", elapsed, secondErr)
		if first != 1 || !store.ReadSQLState(secondErr).Is("57014") || complete || elapsed >= 1500*time.Millisecond {
			t.Errorf("first read = %d, second error = %v, complete = %v, elapsed = %s; want first read 1 and a PostgreSQL timeout on the second read within 1.5 seconds", first, secondErr, complete, elapsed)
		}
		var timeout string
		if err := tx.QueryRow(ctx, `show statement_timeout`).Scan(&timeout); err != nil {
			return err
		}
		if timeout != originalTimeout {
			t.Errorf("statement_timeout after the optional reads = %q, want %q", timeout, originalTimeout)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
