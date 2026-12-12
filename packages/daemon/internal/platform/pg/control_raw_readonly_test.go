package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestControlFromRawReadOnlyRefusesBeforeSend(t *testing.T) {
	pool, sent := tracedPool(t, "legion_pg_fromraw_readonly")
	ctx := context.Background()
	raw, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	tx, err := raw.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = FromRaw(tx, ClassBoot).Exec(ctx, Write("insert into statement_probe values (1) /* raw_readonly_control */"))
	if !errors.Is(err, ErrStatementClass) {
		t.Errorf("FromRaw on a read-only transaction returned %v, want ErrStatementClass", err)
	}
	if got := sent.with("raw_readonly_control"); len(got) != 0 {
		t.Errorf("the read-only transaction sent %q, want no send", got)
	}
}
