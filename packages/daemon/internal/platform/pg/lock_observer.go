package pg

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
)

// LockObserver receives the wait, take and hold at the point where the pool takes a lock.
type LockObserver = lockobserve.Observer

func WithLockObserver(observer LockObserver) Option {
	return func(o *options) { o.lockObserver = observer }
}

func (p *Pool) LockObserver() LockObserver { return p.lockObserver }

// scopeFor finds the timing scope of an observed pool transaction. Standalone registry
// transactions such as the migrator and the leader take can carry their own scope.
func scopeFor(ctx context.Context, tx pgx.Tx) *lockobserve.Scope {
	for tx != nil {
		if guarded, ok := tx.(*storeTx); ok {
			return guarded.locks
		}
		wrapped, ok := tx.(interface{ Unwrap() pgx.Tx })
		if !ok {
			break
		}
		inner := wrapped.Unwrap()
		if inner == nil || inner.Conn() != tx.Conn() {
			break
		}
		tx = inner
	}
	return lockobserve.From(ctx)
}

type registryTake struct {
	key    Key
	each   bool
	shared bool
}

// finish records a take without issuing a second statement for its identity. The
// per-row statements take a lock only when their SELECT found a row.
func (take registryTake) finish(wait lockobserve.Wait, args []any, tag pgconn.CommandTag, err error) {
	if !wait.Active() {
		return
	}
	switch {
	case err != nil:
		wait.Finish(nil, lockobserve.Failed)
	case tag.RowsAffected() == 0:
		wait.Finish(nil, lockobserve.Ignored)
	default:
		wait.Finish(take.identity(args), lockobserve.Taken)
	}
}

type registryIdentity struct {
	key           Key
	shared        bool
	first, second any
}

func (take registryTake) identity(args []any) any {
	id := registryIdentity{key: take.key, shared: take.shared}
	if len(args) > 0 {
		id.first = args[0]
	}
	if len(args) > 1 && !take.each {
		id.second = args[1]
	}
	if reflect.ValueOf(id).Comparable() {
		return id
	}
	return nil
}

func (take registryTake) exec(ctx context.Context, tx pgx.Tx, sql string, args []any) (pgconn.CommandTag, error) {
	if scope := scopeFor(ctx, tx); scope != nil {
		wait := scope.Wait(take.key.Label())
		if take.each {
			rows, err := tx.Query(ctx, sql, args...)
			return take.finishEach(wait, rows, err)
		}
		tag, err := tx.Exec(ctx, sql, args...)
		take.finish(wait, args, tag, err)
		return tag, err
	}
	return tx.Exec(ctx, sql, args...)
}

// finishEach reads the existing SELECT result. Its issue identifies the same
// registry key as a direct take, even when the direct take came first.
func (take registryTake) finishEach(wait lockobserve.Wait, rows pgx.Rows, err error) (pgconn.CommandTag, error) {
	if err != nil {
		wait.Finish(nil, lockobserve.Failed)
		return pgconn.CommandTag{}, err
	}
	wrapped := lockRows{Rows: rows, wait: wait, statement: Statement{take: take}}
	wrapped.Close()
	return rows.CommandTag(), rows.Err()
}

// ObserveTryLock records an immediate session-lock result and returns the start of
// its hold if it succeeded. A refusal never enters the blocking wait series.
func (p *Pool) ObserveTryLock(key Key, took bool, err error) time.Time {
	if p == nil || p.lockObserver == nil || err != nil {
		return time.Time{}
	}
	p.lockObserver.LockWaited(key.Label(), 0, took)
	if took {
		return time.Now()
	}
	return time.Time{}
}

type queuedLock struct {
	position  int
	statement Statement
}

// lockBatchResults reads the original results in order. Close, which pgx also
// uses to consume unread results, must not skip a registered lock's result.
type lockBatchResults struct {
	pgx.BatchResults
	scope *lockobserve.Scope
	locks []queuedLock
	index int
}

func (b *lockBatchResults) nextLock() (Statement, lockobserve.Wait) {
	index := b.index
	b.index++
	if len(b.locks) == 0 || b.locks[0].position != index {
		return Statement{}, lockobserve.Wait{}
	}
	s := b.locks[0].statement
	b.locks = b.locks[1:]
	return s, b.scope.Wait(s.take.key.Label())
}

func (b *lockBatchResults) Exec() (pgconn.CommandTag, error) {
	s, wait := b.nextLock()
	if s.take.each && wait.Active() {
		rows, err := b.BatchResults.Query()
		return s.take.finishEach(wait, rows, err)
	}
	tag, err := b.BatchResults.Exec()
	if s.take.key != (Key{}) {
		s.take.finish(wait, s.args, tag, err)
	}
	return tag, err
}

func (b *lockBatchResults) Query() (pgx.Rows, error) {
	s, wait := b.nextLock()
	rows, err := b.BatchResults.Query()
	if s.take.key != (Key{}) {
		rows = observeLockRows(rows, err, s, wait)
	}
	return rows, err
}

func (b *lockBatchResults) QueryRow() pgx.Row {
	s, wait := b.nextLock()
	row := b.BatchResults.QueryRow()
	if s.take.key != (Key{}) {
		return &lockRow{row: row, wait: wait, statement: s}
	}
	return row
}

func (b *lockBatchResults) Close() error {
	if b.scope == nil {
		return b.BatchResults.Close()
	}
	for len(b.locks) != 0 {
		if _, err := b.Exec(); err != nil {
			return errors.Join(err, b.BatchResults.Close())
		}
	}
	return b.BatchResults.Close()
}

type lockRow struct {
	row       pgx.Row
	wait      lockobserve.Wait
	statement Statement
}

func (r *lockRow) Scan(dest ...any) error {
	var issue string
	if r.statement.take.each && r.wait.Active() {
		err := r.row.Scan(lockScanArgs(dest, &issue)...)
		r.finish(issue, err)
		return err
	}
	if r.statement.take.each {
		return r.row.Scan(lockScanArgs(dest, nil)...)
	}
	err := r.row.Scan(dest...)
	r.finish(issue, err)
	return err
}

func (r *lockRow) finish(issue string, err error) {
	if !r.wait.Active() {
		return
	}
	switch {
	case err == nil:
		id := r.statement.take.identity(r.statement.args)
		if r.statement.take.each {
			id = registryIdentity{key: r.statement.take.key, first: issue}
		}
		r.wait.Finish(id, lockobserve.Taken)
	case errors.Is(err, pgx.ErrNoRows):
		r.wait.Finish(nil, lockobserve.Ignored)
	default:
		r.wait.Finish(nil, lockobserve.Failed)
	}
	r.wait = lockobserve.Wait{}
}

// The final SQL column carries only the lock's identity. Keep the public
// result shape (one void column) the same with or without an observer.
func lockScanArgs(dest []any, identity any) []any {
	if len(dest) == 1 {
		return []any{dest[0], identity}
	}
	return append(dest, identity)
}

type lockRows struct {
	pgx.Rows
	wait      lockobserve.Wait
	statement Statement
	done      bool
}

func observeLockRows(rows pgx.Rows, err error, s Statement, wait lockobserve.Wait) pgx.Rows {
	if err != nil {
		wait.Finish(nil, lockobserve.Failed)
		return rows
	}
	return &lockRows{Rows: rows, wait: wait, statement: s}
}

func (r *lockRows) Close() {
	if !r.done && r.statement.take.each && r.wait.Active() {
		r.Next()
	}
	r.Rows.Close()
	if !r.done {
		r.done = true
		r.statement.take.finish(r.wait, r.statement.args, r.Rows.CommandTag(), r.Rows.Err())
	}
}

func (r *lockRows) Next() bool {
	ok := r.Rows.Next()
	if !r.done && r.wait.Active() {
		r.done = true
		if ok {
			id := r.statement.take.identity(r.statement.args)
			if r.statement.take.each {
				var issue string
				if err := r.Rows.Scan(nil, &issue); err != nil {
					r.wait.Finish(nil, lockobserve.Failed)
					return false
				}
				id = registryIdentity{key: r.statement.take.key, first: issue}
			}
			r.wait.Finish(id, lockobserve.Taken)
		} else {
			r.statement.take.finish(r.wait, r.statement.args, r.Rows.CommandTag(), r.Rows.Err())
		}
	}
	return ok
}

func (r *lockRows) FieldDescriptions() []pgconn.FieldDescription {
	return lockColumns(r.Rows.FieldDescriptions(), r.statement.take.each)
}

func (r *lockRows) RawValues() [][]byte {
	return lockColumns(r.Rows.RawValues(), r.statement.take.each)
}

func (r *lockRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	return lockColumns(values, r.statement.take.each), err
}

func (r *lockRows) Scan(dest ...any) error {
	if r.statement.take.each {
		return r.Rows.Scan(lockScanArgs(dest, nil)...)
	}
	return r.Rows.Scan(dest...)
}

func lockColumns[T any](columns []T, projected bool) []T {
	if projected && len(columns) != 0 {
		last := len(columns) - 1
		return columns[:last:last]
	}
	return columns
}

func (p *Pool) EndSessionHold(key Key, start time.Time) {
	if !start.IsZero() {
		p.lockObserver.LockHeld(key.Label(), time.Since(start))
	}
}
