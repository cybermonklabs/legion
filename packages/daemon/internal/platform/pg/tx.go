package pg

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/jackc/pgx/v5"
)

// Tx is the typed transaction: each statement it sends is a Statement of one class, and a
// read-only transaction refuses a Write, a Copy and a Batch that holds a Write before it sends
// anything. Pool.Write and Pool.Read open one, and FromRaw gives one over a transaction an old
// opener began. Every statement passes the argument rule, as each statement of the pool's own
// transactions does (storeTx).
type Tx interface {
	// Exec sends s and returns its command tag.
	Exec(ctx context.Context, s Statement) (CommandTag, error)
	// Query sends s and returns its rows, which hold the transaction's connection until they close.
	Query(ctx context.Context, s Statement) (Rows, error)
	// QueryRow sends s and returns its first row. A refusal is returned from Scan.
	QueryRow(ctx context.Context, s Statement) Row
	// SendBatch sends b in one round trip. A refusal is returned from each read of the results.
	SendBatch(ctx context.Context, b *Batch) BatchResults
	// CopyFrom copies src into table's columns: a statement of class Copy.
	CopyFrom(ctx context.Context, table Identifier, columns []string, src CopyFromSource) (int64, error)
	// Savepoint runs fn under a savepoint of the transaction. A fn that fails is rolled back to the
	// savepoint, and the hooks it registered with OnCommit are cut; one that succeeds releases it.
	Savepoint(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error
	// Class is the connection class the transaction counts in.
	Class() Class
	// ReadOnly reports whether the transaction began READ ONLY.
	ReadOnly() bool
	// Xid is the transaction's id, which a write's opening batch read; "" in a read-only
	// transaction, and in one a pool that is not this layer's began (FromRaw).
	Xid() string
}

// Isolation is a read-only transaction's isolation level (Pool.Read). A write transaction runs at
// READ COMMITTED (Pool.Write).
type Isolation uint8

const (
	// ReadCommitted takes a snapshot for each statement.
	ReadCommitted Isolation = iota
	// RepeatableRead takes one snapshot for the whole transaction, at its first statement.
	RepeatableRead
	// Serializable is RepeatableRead with the server's serializable checks.
	Serializable
)

// level is the driver's name of the level.
func (i Isolation) level() (pgx.TxIsoLevel, error) {
	switch i {
	case ReadCommitted:
		return pgx.ReadCommitted, nil
	case RepeatableRead:
		return pgx.RepeatableRead, nil
	case Serializable:
		return pgx.Serializable, nil
	default:
		return "", fmt.Errorf("platform/pg: no isolation level %d", i)
	}
}

// Write runs fn in one read-write transaction at READ COMMITTED, in the class ctx names (ClassOf),
// through the same scope, join and lost-reply machinery as every transaction of the store
// (TransactRaw): on a context whose transaction's body still runs, it joins that transaction under
// a savepoint, whichever of the store's doors or this layer opened it; its hooks (OnCommit) run only
// once it committed.
func (p *Pool) Write(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	return p.transact(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

// Read runs fn in one READ ONLY transaction at iso, in the class ctx names (ClassOf), through the
// machinery Write uses. Its transaction refuses a Write, a Copy and a Batch that holds a Write,
// before it sends anything.
func (p *Pool) Read(ctx context.Context, iso Isolation, fn func(ctx context.Context, tx Tx) error) error {
	level, err := iso.level()
	if err != nil {
		return err
	}
	return p.transact(ctx, pgx.TxOptions{IsoLevel: level, AccessMode: pgx.ReadOnly}, fn)
}

// transact runs fn in one transaction of p, opened with options, as TransactRaw runs a store door's
// body. A write transaction it opened, not joined, that commits with no Write, no Batch holding a
// Write and no Copy sent, its declared first statements (WithFirst) included, counts in its
// class's WriteNoWrite and is logged once for each calling stack (noteWroteNothing).
func (p *Pool) transact(ctx context.Context, options pgx.TxOptions, fn func(ctx context.Context, tx Tx) error) error {
	class := ClassOf(ctx)
	readOnly := options.AccessMode == pgx.ReadOnly
	counted := !readOnly && !CommitScoped(ctx) && !declaresWrite(firstOf(ctx))
	var sent writes
	err := TransactRaw(ctx, begins{p}, options, func(ctx context.Context, raw pgx.Tx) error {
		return fn(ctx, &typedTx{raw: raw, class: class, readOnly: readOnly, sent: &sent})
	})
	if err == nil && counted && !sent.write {
		p.noteWroteNothing(class)
	}
	return err
}

// declaresWrite reports whether statements, a transaction's declared first statements, hold a
// Write.
func declaresWrite(statements []Statement) bool {
	for _, s := range statements {
		if s.kind == KindWrite {
			return true
		}
	}
	return false
}

// noteWroteNothing counts a write transaction of class that committed with no write statement,
// and logs it once for each calling stack of the pool (refusalSites.first): a write transaction
// takes an id and a commit record whether it writes or not, so its work belongs in a read-only one.
func (p *Pool) noteWroteNothing(class Class) {
	p.counts.of(class).wroteNothing.Add(1)
	if p.wroteNothing.first(1) {
		p.logger().Warn("legion: a write transaction committed with no write statement; open it read-only",
			"class", class, "stack", string(debug.Stack()))
	}
}

// begins is p as TransactRaw's pool: it begins on p (Pool.BeginRaw), and it is p to a join
// (samePool) and to the log (logOf).
type begins struct{ pool *Pool }

func (b begins) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return b.pool.BeginRaw(ctx, options)
}

// PG is the pool b begins on.
func (b begins) PG() *Pool { return b.pool }

// FromRaw is the typed transaction over tx, a transaction an old opener of the store began, counted
// in class. It opens nothing and sends nothing of its own: it only gives the typed API over tx, in
// one direction. It is read-only where tx began READ ONLY on this layer's pool; a transaction of
// another pool (a test's pgx pool) it treats as read-write, and the server refuses its writes if it
// is not. The last pull request of INFRA-8411 deletes it, with the old openers.
func FromRaw(tx pgx.Tx, class Class) Tx {
	own, ok := tx.(*storeTx)
	return &typedTx{raw: tx, class: class, readOnly: ok && own.readOnly, sent: &writes{}}
}

// typedTx is Tx over a pgx transaction of this layer. sent is shared with its savepoints.
type typedTx struct {
	raw      pgx.Tx
	class    Class
	readOnly bool
	sent     *writes
}

// writes records whether a transaction sent a Write, a Batch holding a Write or a Copy.
type writes struct{ write bool }

// admit refuses s before it is sent: a statement of no class, a refusal its constructor found
// (Lock), and in a read-only transaction a Write. A Write it admits is recorded as sent.
func (t *typedTx) admit(s Statement) error {
	switch {
	case s.kind == 0:
		return errNoClass
	case s.err != nil:
		return s.err
	case t.readOnly && s.kind == KindWrite:
		return fmt.Errorf("%w: %s", ErrStatementClass, s.kind)
	}
	t.sent.write = t.sent.write || s.kind == KindWrite
	return nil
}

func (t *typedTx) Exec(ctx context.Context, s Statement) (CommandTag, error) {
	if err := t.admit(s); err != nil {
		return CommandTag{}, err
	}
	result := s.send(ctx, opExec, t.raw, nil)
	return result.tag, result.err
}

func (t *typedTx) Query(ctx context.Context, s Statement) (Rows, error) {
	if err := t.admit(s); err != nil {
		return nil, err
	}
	result := s.send(ctx, opQuery, t.raw, nil)
	return result.rows, result.err
}

func (t *typedTx) QueryRow(ctx context.Context, s Statement) Row {
	if err := t.admit(s); err != nil {
		return errRow{err: err}
	}
	return s.send(ctx, opQueryRow, t.raw, nil).row
}

func (t *typedTx) SendBatch(ctx context.Context, b *Batch) BatchResults {
	switch {
	case b.err != nil:
		return errBatch{err: b.err}
	case t.readOnly && b.write:
		return errBatch{err: fmt.Errorf("%w: a %s that holds a %s", ErrStatementClass, KindBatch, KindWrite)}
	}
	t.sent.write = t.sent.write || b.write
	return t.raw.SendBatch(ctx, &b.queued)
}

func (t *typedTx) CopyFrom(ctx context.Context, table Identifier, columns []string, src CopyFromSource) (int64, error) {
	if t.readOnly {
		return 0, fmt.Errorf("%w: %s", ErrStatementClass, KindCopy)
	}
	t.sent.write = true
	return t.raw.CopyFrom(ctx, table, columns, src)
}

func (t *typedTx) Savepoint(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	scope := scopeOf(ctx)
	if scope != nil && !scope.writing.Load() {
		scope = nil
	}
	return inSavepoint(ctx, scope, t.raw, func(ctx context.Context, savepoint pgx.Tx) error {
		return fn(ctx, &typedTx{raw: savepoint, class: t.class, readOnly: t.readOnly, sent: t.sent})
	})
}

func (t *typedTx) Class() Class { return t.class }

func (t *typedTx) ReadOnly() bool { return t.readOnly }

func (t *typedTx) Xid() string {
	if own, ok := t.raw.(*storeTx); ok {
		return own.xid
	}
	return ""
}

// errBatch carries a batch's refusal to each read of its results, as errRow carries a row's: no
// statement of the batch was sent.
type errBatch struct{ err error }

func (r errBatch) Exec() (CommandTag, error) { return CommandTag{}, r.err }

func (r errBatch) Query() (Rows, error) { return nil, r.err }

func (r errBatch) QueryRow() Row { return errRow{err: r.err} }

func (r errBatch) Close() error { return r.err }

// Tx is nil: the refused batch began no transaction.
func (r errBatch) Tx() pgx.Tx { return nil }
