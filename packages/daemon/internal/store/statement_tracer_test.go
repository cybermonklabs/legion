package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Dropping any pgx tracer callback must lose an observation here.
func TestStatementTimeCountsEachStatement(t *testing.T) {
	type observation struct {
		sql     string
		elapsed time.Duration
		err     error
	}
	var got []observation
	tracer := NewStatementTracer(func(_ context.Context, sql string, elapsed time.Duration, err error) {
		got = append(got, observation{sql, elapsed, err})
	})
	ctx := context.Background()
	query := tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "select 1"})
	tracer.TraceQueryEnd(query, nil, pgx.TraceQueryEndData{})
	batch := tracer.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{})
	tracer.TraceBatchQuery(batch, nil, pgx.TraceBatchQueryData{SQL: "select 2", ReadStartTime: time.Now()})
	failed := errors.New("failed")
	tracer.TraceBatchQuery(batch, nil, pgx.TraceBatchQueryData{SQL: "select 3", ReadStartTime: time.Now(), Err: failed})
	tracer.TraceBatchEnd(batch, nil, pgx.TraceBatchEndData{})
	copyCtx := tracer.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"items"}})
	tracer.TraceCopyFromEnd(copyCtx, nil, pgx.TraceCopyFromEndData{})
	if len(got) != 4 {
		t.Fatalf("got %d observations, want 4: %+v", len(got), got)
	}
	for i, sql := range []string{"select 1", "select 2", "select 3", `COPY "items"`} {
		if got[i].sql != sql || got[i].elapsed < 0 {
			t.Errorf("observation %d: %+v", i, got[i])
		}
	}
	if !errors.Is(got[2].err, failed) {
		t.Errorf("batch error not observed: %+v", got[2])
	}
}

func TestStatementTimeCountsRealDatabaseStatements(t *testing.T) {
	ctx := context.Background()
	var statements []string
	tracer := NewStatementTracer(func(_ context.Context, sql string, _ time.Duration, _ error) { statements = append(statements, sql) })
	st, err := Open(ctx, emptyDatabase(t), pg.WithTracer(tracer))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, "create temporary table trace_items (n integer)"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "insert into trace_items values (1)"); err != nil {
		t.Fatal(err)
	}
	batch := &pgx.Batch{}
	batch.Queue("insert into trace_items values (2)")
	batch.Queue("insert into trace_items values (3)")
	if err = tx.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"trace_items"}, []string{"n"}, pgx.CopyFromRows([][]any{{4}})); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"insert into trace_items values (1)", "insert into trace_items values (2)", "insert into trace_items values (3)", `COPY "trace_items"`} {
		count := 0
		for _, got := range statements {
			if got == want {
				count++
			}
		}
		if count != 1 {
			t.Errorf("observed %q %d times in %v", want, count, statements)
		}
	}
}

func TestStatementTimeIncludesBlockedBatchExecution(t *testing.T) {
	ctx := context.Background()
	var total time.Duration
	tracer := NewStatementTracer(func(_ context.Context, sql string, elapsed time.Duration, _ error) {
		if sql == "select pg_sleep(0.25)" || sql == "select 1" {
			total += elapsed
		}
	})
	st, err := Open(ctx, emptyDatabase(t), pg.WithTracer(tracer))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	batch := &pgx.Batch{}
	batch.Queue("select pg_sleep(0.25)")
	batch.Queue("select 1")
	start := time.Now()
	results := tx.SendBatch(ctx, batch)
	time.Sleep(350 * time.Millisecond)
	if err := results.Close(); err != nil {
		t.Fatal(err)
	}
	wall := time.Since(start)
	if total < 200*time.Millisecond || total > wall+100*time.Millisecond {
		t.Fatalf("batch statement time %s, wall %s, want the server wait once", total, wall)
	}
}
