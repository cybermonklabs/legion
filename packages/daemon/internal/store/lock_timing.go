package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
)

// LockObserver receives successful waits and holds, and refused try-locks.
// A one-key hashtext value is sign-extended to int64. A two-key value packs
// int64(uint64(uint32(first))<<32 | uint64(uint32(second))) with pair true;
// PostgreSQL keeps that space separate from the one-key space.
type LockObserver = lockobserve.Observer

// SetLockObserver installs the observer for this pool.
func (p *Pool) SetLockObserver(o LockObserver) {
	p.observerMu.Lock()
	p.observer = o
	p.observerMu.Unlock()
}

func (p *Pool) lockObserver() LockObserver {
	p.observerMu.RLock()
	defer p.observerMu.RUnlock()
	return p.observer
}

type advisoryKey struct {
	value int64
	pair  bool
}

// takeXactLock runs the acquisition statement, which returns the key in its
// first column and the lock result in its second.
func takeXactLock(ctx context.Context, tx pgx.Tx, label string, pair bool, sql string, args ...any) error {
	scope := scopeOf(ctx)
	var observer LockObserver
	if own, ok := tx.(*storeTx); ok && own.pool != nil {
		observer = own.pool.lockObserver()
	}
	if observer == nil {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}
	finish := observer.LockWaitStarted(label)
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		finish(0, pair, lockobserve.Failed)
		return err
	}
	var value int64
	var ignored any
	took := rows.Next()
	if took {
		err = rows.Scan(&value, &ignored)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		finish(value, pair, lockobserve.Failed)
		return err
	}
	if !took {
		finish(value, pair, lockobserve.Ignored)
		return nil
	}
	key := advisoryKey{value: value, pair: pair}
	if scope != nil && scope.writing.Load() {
		for _, hold := range scope.heldLocks {
			if hold.key == key {
				finish(value, pair, lockobserve.Ignored)
				return nil
			}
		}
	}
	acquired := time.Now()
	finish(value, pair, lockobserve.Taken)
	if scope != nil && scope.writing.Load() {
		hold := &lockHold{observer: observer, label: label, key: key, acquired: acquired}
		scope.heldLocks = append(scope.heldLocks, hold)
	}
	return nil
}

type lockHold struct {
	observer LockObserver
	label    string
	key      advisoryKey
	acquired time.Time
}

func (h *lockHold) end() {
	if h.observer != nil {
		h.observer.LockHeld(h.label, time.Since(h.acquired))
		h.observer = nil
	}
}

// TakeXactLock lets a caller that cannot import store use its transaction's observer.
func (t *storeTx) TakeXactLock(ctx context.Context, label string, pair bool, sql string, args ...any) error {
	return takeXactLock(ctx, t, label, pair, sql, args...)
}
