package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

type lockStatementCounter struct{ statements int }

func (c *lockStatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.statements++
	return ctx
}
func (*lockStatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTimedLockSendsOneStatementLikeTheOriginal(t *testing.T) {
	ctx := context.Background()
	counter := &lockStatementCounter{}
	st, err := OpenTraced(ctx, emptyDatabase(t), counter)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Pool().SetLockObserver(&lockRecorder{})
	err = Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		before := counter.statements
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil {
			return err
		}
		if got := counter.statements - before; got != 1 {
			t.Errorf("original lock sent %d statements, want 1", got)
		}
		before = counter.statements
		if err := TakeXactLock(ctx, tx, "apply_fact", false, testFactLockSQL); err != nil {
			return err
		}
		if got := counter.statements - before; got != 1 {
			t.Errorf("timed lock sent %d statements, want 1", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
