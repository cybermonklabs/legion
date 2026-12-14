package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Every OnCommitAt hook of one commit is handed one moment, a joined write's among them and with a
// plain hook between them, taken once the transaction has committed; the next commit is handed a
// moment of its own.
func TestEveryOnCommitAtHookOfACommitReadsOneMoment(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	ctx := WithTransactionTracking(context.Background())
	var first []time.Time
	began := time.Now()
	if err := Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		OnCommitAt(ctx, func(at time.Time) { first = append(first, at) })
		OnCommit(ctx, func() { time.Sleep(time.Millisecond) })
		if err := Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			OnCommitAt(ctx, func(at time.Time) { first = append(first, at) })
			return nil
		}); err != nil {
			return err
		}
		OnCommitAt(ctx, func(at time.Time) { first = append(first, at) })
		return nil
	}); err != nil {
		t.Fatalf("Transact: %v", err)
	}
	if len(first) != 3 || !first[0].Equal(first[1]) || !first[0].Equal(first[2]) {
		t.Fatalf("the hooks of one commit were handed %v, want three of one moment", first)
	}
	if first[0].Before(began) {
		t.Fatalf("the hooks were handed %s, before the transaction began at %s: the moment is taken once it committed", first[0], began)
	}
	var second time.Time
	if err := Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		OnCommitAt(ctx, func(at time.Time) { second = at })
		return nil
	}); err != nil {
		t.Fatalf("Transact: %v", err)
	}
	if !second.After(first[0]) {
		t.Fatalf("the next commit's hook was handed %s, want a moment of its own after %s", second, first[0])
	}
}

// OnCommitAt panics where OnCommit does: on a context no transaction scopes.
func TestOnCommitAtPanicsOutsideATransaction(t *testing.T) {
	t.Parallel()
	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		OnCommitAt(context.Background(), func(time.Time) {})
		return nil
	}()
	if recovered == nil || !strings.Contains(fmt.Sprint(recovered), "store.Transact") {
		t.Fatalf("OnCommitAt outside a transaction panicked with %v, want OnCommit's panic naming store.Transact", recovered)
	}
}
