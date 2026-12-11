package store

import (
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// LockObserver receives successful waits and holds, and refused try-locks.
type LockObserver interface {
	LockWaited(label string, wait time.Duration, took bool)
	LockHeld(label string, held time.Duration)
}

// SetLockObserver installs the observer for this pool. It may be changed while the pool is in use.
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

// TakeXactLock records a transaction lock on the outer commit scope. A repeat
// of the same lock statement with the same arguments is reentrant for metrics;
// a different issue's key under the same label is a separate take.
// A raw pgx transaction has no pool observer and executes the SQL unchanged.
func TakeXactLock(ctx context.Context, tx pgx.Tx, label, sql string, args ...any) error {
	scope := scopeOf(ctx)
	var observer LockObserver
	if own, ok := tx.(*storeTx); ok && own.pool != nil { observer = own.pool.lockObserver() }
	if observer == nil { _, err := tx.Exec(ctx, sql, args...); return err }
	if scope != nil && scope.writing.Load() {
		for _, hold := range scope.heldLocks {
			if hold.label == label && hold.sql == sql && reflect.DeepEqual(hold.args, args) {
				_, err := tx.Exec(ctx, sql, args...)
				return err
			}
		}
	}
	finish := beginLockWait(observer, label)
	tag, err := tx.Exec(ctx, sql, args...)
	acquired := time.Now()
	took := err == nil && tag.RowsAffected() != 0
	finish(took)
	if err != nil { return err }
	if !took || scope == nil || !scope.writing.Load() { return nil }
	hold := &lockHold{observer: observer, label: label, sql: sql, args: slices.Clone(args), acquired: acquired}
	scope.heldLocks = append(scope.heldLocks, hold)
	OnEnd(ctx, hold.end)
	return nil
}

type lockHold struct {
	observer LockObserver
	label string
	sql string
	args []any
	acquired time.Time
}

func (h *lockHold) end() {
	if h.observer != nil {
		h.observer.LockHeld(h.label, time.Since(h.acquired))
		h.observer = nil
	}
}

// beginLockWait lets observers expose a wait while it is still in progress.
// The returned function is called once, including when the statement fails.
func beginLockWait(observer LockObserver, label string) func(bool) {
	if live, ok := observer.(interface{ LockWaitStarted(string) func(bool) }); ok {
		return live.LockWaitStarted(label)
	}
	start := time.Now()
	return func(took bool) {
		if took { observer.LockWaited(label, time.Since(start), true) }
	}
}

// TakeXactLock lets packages that store itself imports instrument locks without
// importing store. Raw transactions do not implement this method.
func (t *storeTx) TakeXactLock(ctx context.Context, label, sql string, args ...any) error {
	return TakeXactLock(ctx, t, label, sql, args...)
}
