package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestQueryRefusalsReturnClosableErrorRows(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_query_refusal")
	ctx := poolguard.WithTransactionTracking(context.Background())
	check := func(t *testing.T, rows Rows, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("Query error = %v, want %v", err, want)
		}
		if rows == nil {
			t.Error("Query returned nil rows; Close must be safe before checking the error")
			return
		}
		defer rows.Close()
		if rows.Next() || !errors.Is(rows.Err(), want) {
			t.Errorf("refused rows: Next or Err did not report %v", want)
		}
		if _, err := rows.Values(); !errors.Is(err, want) {
			t.Errorf("refused rows Values = %v, want %v", err, want)
		}
	}
	if err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
		rows, err := tx.Query(ctx, Write("insert into statement_probe values (1) /* refused_query_rows */"))
		check(t, rows, err, ErrStatementClass)
		var batch Batch
		batch.Queue(Write("insert into statement_probe values (2) /* refused_query_rows */"))
		results := tx.SendBatch(ctx, &batch)
		rows, err = results.Query()
		check(t, rows, err, ErrStatementClass)
		_ = results.Close()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := FromRaw(nil, ClassBoot).Query(ctx, Read("select 1 /* refused_query_rows */"))
	check(t, rows, err, ErrUnrecognizedRawTx)
	if got := sent.with("refused_query_rows"); len(got) != 0 {
		t.Fatalf("refused queries sent %q, want none", got)
	}
}
