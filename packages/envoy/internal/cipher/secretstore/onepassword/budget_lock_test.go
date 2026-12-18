package onepassword_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBudgetLockWaitEndsWithTheSpendContext(t *testing.T) {
	r := newBudgetRig(t, 300)
	ctx := testwait.Context(t)
	budget := onepassword.NewBudget(r.db, r.limit, r.clock.Now, nil)
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	// Hold the previous release's literal key independently of the registry.
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(8330042)`); err != nil {
		t.Fatal(err)
	}

	spendCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		paid bool
		err  error
	}
	done := make(chan result, 1)
	go func() {
		paid, err := budget.Spend(spendCtx, onepassword.SpendRead, 1)
		done <- result{paid, err}
	}()
	storetest.AwaitLockWaiters(t, r.pool, holder, 1)
	cancel()
	got := testwait.Receive(t, "the canceled Spend to stop waiting for the request count lock", done)
	if got.paid || !errors.Is(got.err, context.Canceled) || !strings.Contains(got.err.Error(), "lock the 1Password request count") {
		t.Fatalf("canceled Spend: paid=%t, error=%v; want false and context.Canceled naming the request count lock", got.paid, got.err)
	}
	if got := r.count(t); got != 0 {
		t.Fatalf("count after canceled Spend = %d, want 0", got)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if paid, err := budget.Spend(ctx, onepassword.SpendRead, 1); !paid || err != nil {
		t.Fatalf("fresh Spend after cancellation: paid=%t, error=%v; want true and no error", paid, err)
	}
	if got := r.count(t); got != 1 {
		t.Fatalf("count after fresh Spend = %d, want 1", got)
	}
}

func TestBudgetLockFailureDoesNotReadOrChangeTheCount(t *testing.T) {
	r := newBudgetRig(t, 300)
	lockErr := errors.New("request count lock unavailable")
	db := &budgetLockFailureDatabase{database: r.db, lockErr: lockErr}
	budget := onepassword.NewBudget(db, r.limit, r.clock.Now, nil)
	paid, err := budget.Spend(testwait.Context(t), onepassword.SpendRead, 1)
	if paid || !errors.Is(err, lockErr) || !strings.Contains(err.Error(), "lock the 1Password request count") {
		t.Fatalf("Spend with a failed lock: paid=%t, error=%v; want false and the lock error naming the request count lock", paid, err)
	}
	if db.execCalled || db.queryRowCalled {
		t.Errorf("failed lock reached the count: Exec=%t, QueryRow=%t; want neither", db.execCalled, db.queryRowCalled)
	}
	if got := r.count(t); got != 0 {
		t.Errorf("count after failed lock = %d, want 0", got)
	}
}

type budgetLockFailureDatabase struct {
	database                   secretstore.Database
	lockErr                    error
	execCalled, queryRowCalled bool
}

func (d *budgetLockFailureDatabase) InTx(ctx context.Context, fn func(secretstore.Tx) error) error {
	return d.database.InTx(ctx, func(tx secretstore.Tx) error {
		return fn(budgetLockFailureTx{tx: tx, database: d})
	})
}

type budgetLockFailureTx struct {
	tx       secretstore.Tx
	database *budgetLockFailureDatabase
}

func (t budgetLockFailureTx) LockRequestCount(context.Context) error {
	return t.database.lockErr
}

func (t budgetLockFailureTx) Exec(ctx context.Context, sql string, args ...any) error {
	t.database.execCalled = true
	return t.tx.Exec(ctx, sql, args...)
}

func (t budgetLockFailureTx) QueryRow(ctx context.Context, sql string, args ...any) secretstore.Row {
	t.database.queryRowCalled = true
	return t.tx.QueryRow(ctx, sql, args...)
}
