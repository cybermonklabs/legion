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
	wrapped := lockRows{Rows: rows, wait: lockResultWait{single: wait}, statement: Statement{take: take}}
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

// batchWaits holds live observations in result order, without changing the queued SQL
// or the reusable Batch. A batch with no new observed locks needs no wait storage.
type batchWaits []lockobserve.Wait

func (w *batchWaits) start(scope *lockobserve.Scope, s Statement, index, count int) {
	var wait lockobserve.Wait
	if s.take.each {
		wait = scope.Wait(s.take.key.Label())
	} else {
		wait = scope.WaitFirst(s.take.key.Label(), s.take.identity(s.args))
	}
	if wait.Active() {
		if *w == nil {
			*w = make(batchWaits, count)
		}
		(*w)[index] = wait
	}
}

func (w batchWaits) take(index int) lockobserve.Wait {
	if len(w) == 0 {
		return lockobserve.Wait{}
	}
	wait := w[index]
	w[index] = lockobserve.Wait{}
	return wait
}

func (w batchWaits) discard() {
	for i := range w {
		w.take(i).Finish(nil, lockobserve.Ignored)
	}
}

// lockBatchResults reads the original results in order, including unread locks on Close.
// It retains observations handed to Row or Rows so Close and transaction end can discard them.
type lockBatchResults struct {
	pgx.BatchResults
	locks []queuedLock
	waits batchWaits
	owner *storeTx
	index int
	next  int
}

func (b *lockBatchResults) discard() {
	if b != nil && b.owner != nil {
		b.waits.discard()
		b.owner.lockBatch = nil
		b.owner = nil
	}
}

func (b *lockBatchResults) discardUnreadResult() {
	if b.owner != nil && b.next != 0 {
		b.waits.take(b.next-1).Finish(nil, lockobserve.Ignored)
	}
}

// lockResultWait uses the batch's slot when a batch owns the wait, and its own
// slot for an individual statement. Failing a result discards the unread tail.
type lockResultWait struct {
	single lockobserve.Wait
	batch  *lockBatchResults
	slot   int
}

func (w *lockResultWait) entry() *lockobserve.Wait {
	if w.batch != nil && w.slot >= 0 {
		return &w.batch.waits[w.slot]
	}
	return &w.single
}

func (w *lockResultWait) take() lockobserve.Wait {
	entry := w.entry()
	wait := *entry
	*entry = lockobserve.Wait{}
	return wait
}

func (w *lockResultWait) abort(err error) {
	if err != nil {
		w.batch.discard()
	}
}

func (b *lockBatchResults) nextLock() (Statement, lockResultWait) {
	b.discardUnreadResult()
	var wait lockResultWait
	if b.owner != nil {
		wait.batch, wait.slot = b, -1
	}
	index := b.index
	b.index++
	if b.next == len(b.locks) || b.locks[b.next].position != index {
		return Statement{}, wait
	}
	wait.slot = b.next
	s := b.locks[b.next].statement
	b.next++
	return s, wait
}

func (b *lockBatchResults) Exec() (pgconn.CommandTag, error) {
	s, wait := b.nextLock()
	if s.take.each && wait.entry().Active() {
		rows, err := b.BatchResults.Query()
		tag, err := s.take.finishEach(wait.take(), rows, err)
		wait.abort(err)
		return tag, err
	}
	tag, err := b.BatchResults.Exec()
	s.take.finish(wait.take(), s.args, tag, err)
	wait.abort(err)
	return tag, err
}

func (b *lockBatchResults) Query() (pgx.Rows, error) {
	s, wait := b.nextLock()
	rows, err := b.BatchResults.Query()
	if wait.batch != nil || s.take.each {
		rows = observeLockRows(rows, err, s, wait)
	}
	return rows, err
}

func (b *lockBatchResults) QueryRow() pgx.Row {
	s, wait := b.nextLock()
	row := b.BatchResults.QueryRow()
	if wait.batch != nil || s.take.each {
		return &lockRow{row: row, wait: wait, statement: s}
	}
	return row
}

func (b *lockBatchResults) Close() error {
	b.discardUnreadResult()
	defer b.discard()
	if b.waits != nil {
		for b.next < len(b.locks) {
			if _, err := b.Exec(); err != nil {
				return errors.Join(err, b.BatchResults.Close())
			}
		}
	}
	return b.BatchResults.Close()
}

type lockRow struct {
	row       pgx.Row
	wait      lockResultWait
	statement Statement
}

func (r *lockRow) Scan(dest ...any) error {
	var issue string
	if r.statement.take.each {
		var target any
		if r.wait.entry().Active() {
			target = &issue
		}
		dest = lockScanArgs(dest, target)
	}
	err := r.row.Scan(dest...)
	wait := r.wait.take()
	switch {
	case err == nil:
		if wait.Active() {
			wait.Finish(r.statement.lockRowIdentity(issue), lockobserve.Taken)
		}
	case errors.Is(err, pgx.ErrNoRows):
		wait.Finish(nil, lockobserve.Ignored)
	default:
		wait.Finish(nil, lockobserve.Failed)
		r.wait.abort(err)
	}
	return err
}

func (s Statement) lockRowIdentity(issue string) any {
	if s.take.each {
		return registryIdentity{key: s.take.key, first: issue}
	}
	return s.take.identity(s.args)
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
	wait      lockResultWait
	statement Statement
}

func observeLockRows(rows pgx.Rows, err error, s Statement, wait lockResultWait) pgx.Rows {
	if err != nil {
		wait.take().Finish(nil, lockobserve.Failed)
		wait.abort(err)
		return rows
	}
	return &lockRows{Rows: rows, wait: wait, statement: s}
}

func (r *lockRows) Close() {
	if r.statement.take.each && r.wait.entry().Active() {
		r.Next()
	}
	r.Rows.Close()
	r.finish()
}

func (r *lockRows) finish() {
	err := r.Rows.Err()
	r.statement.take.finish(r.wait.take(), r.statement.args, r.Rows.CommandTag(), err)
	r.wait.abort(err)
}

func (r *lockRows) Next() bool {
	ok := r.Rows.Next()
	if !ok {
		r.finish()
		return false
	}
	if !r.wait.entry().Active() {
		return true
	}
	var issue string
	if r.statement.take.each {
		if err := r.Rows.Scan(nil, &issue); err != nil {
			r.wait.take().Finish(nil, lockobserve.Failed)
			r.wait.abort(err)
			return false
		}
	}
	r.wait.take().Finish(r.statement.lockRowIdentity(issue), lockobserve.Taken)
	return true
}

func (r *lockRows) FieldDescriptions() []pgconn.FieldDescription {
	return lockColumns(r.Rows.FieldDescriptions(), r.statement.take.each)
}

func (r *lockRows) RawValues() [][]byte {
	return lockColumns(r.Rows.RawValues(), r.statement.take.each)
}

func (r *lockRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	r.wait.abort(err)
	return lockColumns(values, r.statement.take.each), err
}

func (r *lockRows) Scan(dest ...any) error {
	if r.statement.take.each {
		dest = lockScanArgs(dest, nil)
	}
	err := r.Rows.Scan(dest...)
	r.wait.abort(err)
	return err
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
