package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestJoinedTracerObservesRealQueryBatchAndCopy(t *testing.T) {
	ctx := context.Background()
	var first, second []string
	var firstTime, secondTime time.Duration
	observe := func(into *[]string, total *time.Duration) store.StatementObserver {
		return func(_ context.Context, sql string, elapsed time.Duration, _ error) {
			*into = append(*into, sql)
			if sql == "select pg_sleep(0.25)" {
				*total += elapsed
			}
		}
	}
	tracer := joinedTracer{first: store.NewStatementTracer(observe(&first, &firstTime)), second: store.NewStatementTracer(observe(&second, &secondTime))}
	st, err := store.OpenTraced(ctx, testdb.Database(t, "joined_tracer"), tracer)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, "create temporary table series_trace (n integer)"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "insert into series_trace values (1)"); err != nil {
		t.Fatal(err)
	}
	batch := &pgx.Batch{}
	batch.Queue("insert into series_trace values (2)")
	batch.Queue("insert into series_trace values (3)")
	if err = tx.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"series_trace"}, []string{"n"}, pgx.CopyFromRows([][]any{{4}})); err != nil {
		t.Fatal(err)
	}
	wait := &pgx.Batch{}
	wait.Queue("select pg_sleep(0.25)")
	results := tx.SendBatch(ctx, wait)
	time.Sleep(350 * time.Millisecond)
	if err := results.Close(); err != nil {
		t.Fatal(err)
	}
	if firstTime < 200*time.Millisecond || secondTime < 200*time.Millisecond {
		t.Errorf("joined batch times = %s and %s, want both to include the wait", firstTime, secondTime)
	}
	for name, seen := range map[string][]string{"first": first, "second": second} {
		for _, want := range []string{"insert into series_trace values (1)", "insert into series_trace values (2)", "insert into series_trace values (3)", `COPY "series_trace"`} {
			count := 0
			for _, got := range seen {
				if got == want {
					count++
				}
			}
			if count != 1 {
				t.Errorf("%s observed %q %d times in %v", name, want, count, seen)
			}
		}
	}
}
