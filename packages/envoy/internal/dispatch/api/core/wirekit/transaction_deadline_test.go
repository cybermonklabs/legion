package wirekit

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type stalledTx struct{ pgx.Tx }

func (stalledTx) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}

func TestABoundThatEndsWhileItIsSetHasPassed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, bound := WithTransactionBound(t.Context())
		if _, _, err := bound.Start(ctx, stalledTx{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a bound that ended while it was set answered %v, want context.DeadlineExceeded", err)
		}
		if !bound.Passed {
			t.Error("a bound that ended while it was set has not passed")
		}
	})
}
