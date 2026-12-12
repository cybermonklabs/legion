package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
)

func TestEveryStatementKindRefusesAForeignRewriter(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_rewriter_guard")
	ctx := poolguard.WithTransactionTracking(context.Background())
	forged := forgedLockQuery{}
	for _, row := range []struct {
		name string
		s    Statement
	}{
		{"Write", Write("insert into statement_probe values ($1) /* forged_rw */", forged)},
		{"Read", Read("select 1 /* forged_rw */", forged)},
		{"Observe", Observe("select 1 /* forged_rw */", forged)},
		{"Lock", Lock(KeyIntakeGiveUpNotice, forged)},
		{"LockEach", LockEach(KeyOutboxLifecycle, forged, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(sent.with("forged_rw")) + len(sent.with("pg_advisory"))
			err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
				_, err := tx.Exec(ctx, row.s)
				return err
			})
			if row.name == "Lock" || row.name == "LockEach" {
				if !errors.Is(err, ErrLockArgument) {
					t.Errorf("%s = %v, want ErrLockArgument", row.name, err)
				}
			} else {
				if !errors.Is(err, ErrStatementArgument) {
					t.Errorf("%s = %v, want ErrStatementArgument", row.name, err)
				}
			}
			after := len(sent.with("forged_rw")) + len(sent.with("pg_advisory"))
			if after != before {
				t.Errorf("%s sent statements with forged text", row.name)
			}
		})
	}
}

func TestNamedArgsPassReadObserveWrite(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_named_args")
	ctx := poolguard.WithTransactionTracking(context.Background())
	named := pgx.NamedArgs{"n": "1"}
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Write("insert into statement_probe values (@n)", named)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, Read("select 1 where @n = @n", named)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := probeRows(t, pool); n != 1 {
		t.Fatalf("NamedArgs wrote %d rows, want 1", n)
	}
}
