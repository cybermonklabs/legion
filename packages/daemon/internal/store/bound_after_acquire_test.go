package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAClaimWriteQueuedForAConnectionIsBoundedByItsOwnTimeNotByTheQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const write, held = 500 * time.Millisecond, 1500 * time.Millisecond
	diagnostic := newClaimWriteDiagnostic(t)
	one := secondStore(t, migratedStore(t), func(config *pgxpool.Config) {
		config.MaxConns = 1
		diagnostic.configure(config)
	})
	c := supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-209", Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle}
	seed := diagnostic.beginCall(t, ctx, "seed_claim")
	err := one.PutClaim(ctx, c)
	diagnostic.endCall(seed, err)
	if err != nil {
		t.Fatalf("seed the claim: %v", err)
	}
	holdTheConnection := func(t *testing.T) (<-chan error, time.Time) {
		t.Helper()
		holding, ended := make(chan time.Time, 1), make(chan error, 1)
		holderCtx := pg.ForConcurrentWorker(ctx)
		holder := diagnostic.beginCall(t, holderCtx, "holder")
		go func() {
			err := Transact(holderCtx, one.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				diagnostic.observe(ctx, tx.Conn(), holder, "holder", "holder_enter", nil, nil)
				holding <- time.Now()
				_, err := tx.Exec(ctx, "select pg_sleep($1)", held.Seconds())
				return err
			})
			diagnostic.endCall(holder, err)
			ended <- err
		}()
		return ended, testwait.Receive(t, "the holder to take the pool's one connection", holding)
	}
	stored := func(t *testing.T) supervise.ClaimState {
		t.Helper()
		var state string
		read := diagnostic.beginCall(t, ctx, "state_read")
		err := one.Pool().QueryRow(ctx, `select state from claims where token = $1`, c.Token).Scan(&state)
		diagnostic.endCall(read, err)
		if err != nil {
			t.Fatalf("read the claim: %v", err)
		}
		return supervise.ClaimState(state)
	}

	t.Run("the bound over the whole write cuts it in the queue", func(t *testing.T) {
		diagnostic.leaf(t)
		ended, _ := holdTheConnection(t)
		bounded, cancel := context.WithTimeout(pg.ForConcurrentWorker(ctx), write)
		defer cancel()
		queued := c
		queued.State = supervise.StateQueued
		call := diagnostic.beginCall(t, bounded, "put_claim")
		err := one.PutClaim(bounded, queued)
		diagnostic.endCall(call, err)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a write queued %s behind the pool's one connection under a %s bound over the whole write = %v, want the deadline: the queue alone outlasts it", held, write, err)
		}
		if began(err) {
			t.Fatalf("a write cut in the pool's queue = %v answers WriteBegun, want no mark: the database was never handed it", err)
		}
		if err := testwait.Receive(t, "the holding transaction to end", ended); err != nil {
			t.Fatalf("the transaction that held the connection: %v", err)
		}
	})

	t.Run("the bound after the connection lets it wait and land", func(t *testing.T) {
		diagnostic.leaf(t)
		ended, heldAt := holdTheConnection(t)
		bounded, cancel := pg.BoundAfterAcquire(pg.ForConcurrentWorker(ctx), 10*time.Second, write)
		defer cancel()
		queued := c
		queued.State = supervise.StateQueued
		call := diagnostic.beginCall(t, bounded, "put_claim")
		err := one.PutClaim(bounded, queued)
		diagnostic.endCall(call, err)
		if err != nil {
			t.Fatalf("a write queued %s behind the pool's one connection, bounded %s after it holds one = %v, want it landed", held, write, err)
		}
		if waited := time.Since(heldAt); waited < held {
			t.Fatalf("the write landed %s after the connection was taken, want after the %s it was held: it did not queue, so this proves nothing", waited, held)
		}
		if got := stored(t); got != supervise.StateQueued {
			t.Fatalf("the claim reads %s, want the queued write's %s", got, supervise.StateQueued)
		}
		if err := testwait.Receive(t, "the holding transaction to end", ended); err != nil {
			t.Fatalf("the transaction that held the connection: %v", err)
		}
	})

	t.Run("the bound after the connection still cuts a slow write", func(t *testing.T) {
		diagnostic.leaf(t)
		bounded, cancel := pg.BoundAfterAcquire(pg.ForConcurrentWorker(ctx), 10*time.Second, write)
		defer cancel()
		started := time.Now()
		call := diagnostic.beginCall(t, bounded, "slow_write")
		err := Transact(bounded, one.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			diagnostic.observe(ctx, tx.Conn(), call, "slow_write", "body_enter", nil, nil)
			_, err := tx.Exec(ctx, "select pg_sleep($1)", held.Seconds())
			return err
		})
		diagnostic.endCall(call, err)
		if err == nil {
			t.Fatalf("a write that holds its connection %s under a %s bound answered nil, want it cut", held, write)
		}
		if !began(err) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a write cut after its BEGIN = %v, want the deadline under the WriteBegun mark: the database was handed it", err)
		}
		if took := time.Since(started); took > held {
			t.Fatalf("the slow write was cut after %s, want at about its %s bound, before the database's %s", took, write, held)
		}
	})

	t.Run("the acquire bound ends a wait nobody frees", func(t *testing.T) {
		diagnostic.leaf(t)
		ended, _ := holdTheConnection(t)
		bounded, cancel := pg.BoundAfterAcquire(pg.ForConcurrentWorker(ctx), 300*time.Millisecond, write)
		defer cancel()
		queued := c
		queued.State = supervise.StateIdle
		call := diagnostic.beginCall(t, bounded, "put_claim")
		err := one.PutClaim(bounded, queued)
		diagnostic.endCall(call, err)
		if !errors.Is(err, pg.ErrAcquireBound) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a write that waited its whole 300ms for the pool's one connection = %v, want the acquire bound's error naming the deadline", err)
		}
		if began(err) {
			t.Fatalf("a write the acquire bound ended = %v answers WriteBegun, want no mark: it never had a connection", err)
		}
		if err := testwait.Receive(t, "the holding transaction to end", ended); err != nil {
			t.Fatalf("the transaction that held the connection: %v", err)
		}
	})
}

func began(err error) bool {
	var begun pg.BegunWriteError
	return errors.As(err, &begun) && begun.WriteBegun()
}
