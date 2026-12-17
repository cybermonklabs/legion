package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFromRawRefusesAnUnrecognizedTransactionBeforeSending(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_unrecognized_raw")
	ctx := context.Background()
	rawPool, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer rawPool.Close()

	for _, mode := range []pgx.TxAccessMode{pgx.ReadOnly, pgx.ReadWrite} {
		t.Run(string(mode), func(t *testing.T) {
			raw, err := rawPool.BeginTx(ctx, pgx.TxOptions{AccessMode: mode})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = raw.Rollback(ctx) }()
			tx := FromRaw(raw, ClassBoot)
			if tx.Class() != ClassBoot {
				t.Fatalf("class = %s, want boot", tx.Class())
			}
			if _, err := tx.Exec(ctx, Write("insert into statement_probe values (1) /* foreign_raw */")); !errors.Is(err, ErrUnrecognizedRawTx) {
				t.Errorf("Exec = %v, want ErrUnrecognizedRawTx", err)
			}
			rows, err := tx.Query(ctx, Read("select 1 /* foreign_raw */"))
			if rows != nil {
				rows.Close()
			}
			if !errors.Is(err, ErrUnrecognizedRawTx) {
				t.Errorf("Query = %v, want ErrUnrecognizedRawTx", err)
			}
			var n int
			if err := tx.QueryRow(ctx, Observe("select 1 /* foreign_raw */")).Scan(&n); !errors.Is(err, ErrUnrecognizedRawTx) {
				t.Errorf("QueryRow = %v, want ErrUnrecognizedRawTx", err)
			}
			var batch Batch
			batch.Queue(Read("select 1 /* foreign_raw */"))
			result := tx.SendBatch(ctx, &batch)
			if _, err := result.Exec(); !errors.Is(err, ErrUnrecognizedRawTx) {
				t.Errorf("SendBatch = %v, want ErrUnrecognizedRawTx", err)
			}
			_ = result.Close()
			if _, err := tx.CopyFrom(ctx, Identifier{"statement_probe"}, []string{"id"}, CopyFromRows([][]any{{2}})); !errors.Is(err, ErrUnrecognizedRawTx) {
				t.Errorf("CopyFrom = %v, want ErrUnrecognizedRawTx", err)
			}
			called := false
			if err := tx.Savepoint(ctx, func(context.Context, Tx) error { called = true; return nil }); !errors.Is(err, ErrUnrecognizedRawTx) || called {
				t.Errorf("Savepoint = %v, callback called=%t; want refusal before callback", err, called)
			}
		})
	}
	if got := sent.with("foreign_raw"); len(got) != 0 {
		t.Errorf("unrecognized transactions sent %q, want nothing", got)
	}
	if got := sent.with(`copy "statement_probe"`); len(got) != 0 {
		t.Errorf("unrecognized transactions sent COPY: %q", got)
	}
	if got := sent.with("savepoint"); len(got) != 0 {
		t.Errorf("unrecognized transactions sent a savepoint: %q", got)
	}
	var nilTx *storeTx
	if _, err := FromRaw(nilTx, ClassBoot).Exec(ctx, Read("select 1")); !errors.Is(err, ErrUnrecognizedRawTx) {
		t.Errorf("typed nil raw transaction = %v, want ErrUnrecognizedRawTx", err)
	}
}

// An old opener's read-only body that runs inside another read-only body gets a savepoint of the
// open transaction, which keeps its read-only mode, so FromRaw over it refuses a Write before it is
// sent.
func TestFromRawOverAJoinedReadOnlyTransactionRefusesAWrite(t *testing.T) {
	t.Parallel()
	ctx := Track(context.Background(), ClassFacts)
	pool, sent := tracedPool(t, "legion_pg_from_raw_joined")
	readOnly := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	err := TransactRaw(ctx, begins{pool}, readOnly, func(ctx context.Context, _ pgx.Tx) error {
		return TransactRaw(ctx, begins{pool}, readOnly, func(ctx context.Context, joined pgx.Tx) error {
			_, err := FromRaw(joined, ClassFacts).Exec(ctx, Write("insert into statement_probe values (1) /* from_raw_joined */"))
			if !errors.Is(err, ErrStatementClass) {
				t.Errorf("a Write through FromRaw over a joined read-only transaction = %v, want ErrStatementClass", err)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("TransactRaw: %v", err)
	}
	if got := sent.with("from_raw_joined"); len(got) != 0 {
		t.Fatalf("the server received the refused write: %q", got)
	}
}
