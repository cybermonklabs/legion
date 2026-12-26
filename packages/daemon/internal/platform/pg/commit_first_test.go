package pg

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFirstCommitHooksRunBeforeOrdinaryHooksAndRollbackWithSavepoints(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_first_hooks")
	ctx := poolguard.WithTransactionTracking(context.Background())
	var hooks joinedHooks
	failure := errors.New("rolled back")
	err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		OnCommit(ctx, hooks.hook("ordinary-before"))
		OnCommitFirst(ctx, hooks.hook("first-before"))
		if err := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			OnCommitFirst(ctx, hooks.hook("first-rolled-back"))
			OnCommit(ctx, hooks.hook("ordinary-rolled-back"))
			return failure
		}); !errors.Is(err, failure) {
			t.Errorf("failed savepoint = %v, want %v", err, failure)
			return failure
		}
		if err := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			OnCommit(ctx, hooks.hook("ordinary-kept"))
			OnCommitFirst(ctx, hooks.hook("first-kept"))
			return nil
		}); err != nil {
			return err
		}
		if err := pool.Write(ctx, func(ctx context.Context, _ Tx) error {
			OnCommitFirst(ctx, hooks.hook("first-joined-cut"))
			return failure
		}); !errors.Is(err, failure) {
			t.Errorf("failed joined write = %v, want %v", err, failure)
			return failure
		}
		if err := pool.Write(ctx, func(ctx context.Context, _ Tx) error {
			OnCommitFirst(ctx, hooks.hook("first-joined-kept"))
			return nil
		}); err != nil {
			return err
		}
		OnCommitFirst(ctx, hooks.hook("first-after"))
		OnCommit(ctx, hooks.hook("ordinary-after"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"first-before", "first-kept", "first-joined-kept", "first-after", "ordinary-before", "ordinary-kept", "ordinary-after"}
	if got := hooks.order(); !slices.Equal(got, want) {
		t.Fatalf("commit hooks ran %v, want %v", got, want)
	}
	var rolledBack joinedHooks
	err = pool.Write(ctx, func(ctx context.Context, _ Tx) error {
		OnCommitFirst(ctx, rolledBack.hook("first"))
		OnCommit(ctx, rolledBack.hook("ordinary"))
		return failure
	})
	if !errors.Is(err, failure) || len(rolledBack.order()) != 0 {
		t.Fatalf("rollback = %v, hooks = %v; want failure and no hooks", err, rolledBack.order())
	}
}

func TestBeforeCommitWritesShareRollbackAndSavepointScope(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"commit", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig := newCommitRig(t)
			ctx := poolguard.WithTransactionTracking(t.Context())
			abort := errors.New("abort the write")
			err := Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := insertProbe(ctx, tx, 1); err != nil {
					return err
				}
				if err := Savepoint(ctx, tx, func(ctx context.Context, _ pgx.Tx) error {
					BeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
						_, err := insertProbe(ctx, tx, 1)
						return err
					})
					return abort
				}); !errors.Is(err, abort) {
					return err
				}
				if err := Savepoint(ctx, tx, func(ctx context.Context, _ pgx.Tx) error {
					BeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
						if _, err := insertProbe(ctx, tx, 2); err != nil {
							return err
						}
						OnCommit(ctx, func() { rig.hooks.Add(1) })
						return nil
					})
					return nil
				}); err != nil {
					return err
				}
				if mode == "rollback" {
					BeforeCommit(ctx, func(context.Context, pgx.Tx) error { return abort })
				}
				return nil
			})
			if mode == "rollback" {
				if !errors.Is(err, abort) || rig.rows(t, ctx) != 0 {
					t.Fatalf("rollback = %v, rows = %d; want the abort and no rows", err, rig.rows(t, ctx))
				}
				rig.wantHooks(t, 0)
			} else {
				if err != nil || rig.rows(t, ctx) != 2 {
					t.Fatalf("commit = %v, rows = %d; want the body and the final write", err, rig.rows(t, ctx))
				}
				rig.wantHooks(t, 1)
			}
		})
	}
}

func TestFirstCommitHooksRunBeforeOrdinaryHooksAfterUnknownOutcome(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	var hooks joinedHooks
	fired := rig.fault.Cut(commitMatch, testdb.CutAfterCommitRefusing)
	err := Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := insertProbe(ctx, tx, 1); err != nil {
			return err
		}
		OnCommit(ctx, hooks.hook("ordinary"))
		OnCommitFirst(ctx, hooks.hook("first-1"))
		OnCommitFirst(ctx, hooks.hook("first-2"))
		OnCommitOutcomeUnknown(ctx, hooks.hook("unknown"))
		return nil
	})
	testdb.Met(t, fired)
	if !errors.Is(err, ErrCommitOutcomeUnknown) || !slices.Equal(hooks.order(), []string{"unknown"}) {
		t.Fatalf("uncertain commit = %v, hooks = %v; want unknown and only its hook", err, hooks.order())
	}
	rig.fault.Refuse(false)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the watcher to run commit hooks", func() bool {
		return len(hooks.order()) == 4
	})
	want := []string{"unknown", "first-1", "first-2", "ordinary"}
	if got := hooks.order(); !slices.Equal(got, want) {
		t.Fatalf("hooks = %v, want %v", got, want)
	}
}

func TestADeclaredFirstWriteWhoseReplyIsLostSettlesByItsID(t *testing.T) {
	t.Parallel()
	t.Run("committed", func(t *testing.T) {
		t.Parallel()
		rig := newCommitRig(t)
		ctx, cancel := context.WithCancel(WithFirst(poolguard.WithTransactionTracking(context.Background()), Lock(KeyMigrate)))
		defer cancel()
		fired := rig.fault.HoldReply(commitMatch, time.Hour)
		done := rig.transact(ctx, rig.write)
		testdb.Met(t, fired)
		rig.waitVisible(t)
		cancel()
		if got := returned(t, done); got.err != nil {
			t.Fatalf("Transact = %v, want nil: the store says the declared-first write committed", got.err)
		}
		rig.wantHooks(t, 1)
	})
	t.Run("not committed", func(t *testing.T) {
		t.Parallel()
		rig := newCommitRig(t)
		ctx := WithFirst(poolguard.WithTransactionTracking(context.Background()), Lock(KeyMigrate))
		fired := rig.fault.Cut(commitMatch, testdb.CutBeforeCommit)
		done := rig.transact(ctx, rig.write)
		testdb.Met(t, fired)
		got := returned(t, done)
		if got.err == nil || errors.Is(got.err, ErrCommitOutcomeUnknown) {
			t.Fatalf("Transact = %v, want the error of a transaction the store says did not commit", got.err)
		}
		rig.wantHooks(t, 0)
	})
}

func TestOpenedInAConcurrentWorkersTransactionIsItsOwn(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	pool, err := Open(ctx, leaderDatabase(t, "legion_pg_first_worker"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	declared := WithFirst(ctx, Write("insert into statement_probe values (9)"))
	err = pool.Write(declared, func(body context.Context, _ Tx) error {
		if len(Opened(body)) != 1 {
			t.Fatalf("the outer body's Opened = %v, want the declared insert's tag", Opened(body))
		}
		worker := ForConcurrentWorker(body)
		if err := pool.Write(worker, func(inner context.Context, _ Tx) error {
			if got := Opened(inner); got != nil {
				t.Errorf("Opened in the worker's own write, which declared nothing = %v, want none", got)
			}
			return nil
		}); err != nil {
			return err
		}
		return pool.Write(WithFirst(worker, Write("insert into statement_probe values (10)"), Write("insert into statement_probe values (11)")),
			func(inner context.Context, _ Tx) error {
				if got := Opened(inner); len(got) != 2 {
					t.Errorf("Opened in the worker's own write that declared two statements = %v, want its two tags", got)
				}
				return nil
			})
	})
	if err != nil {
		t.Fatal(err)
	}
}
