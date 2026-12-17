package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Tx is the typed transaction: each statement it sends is a Statement of one class, and a
// read-only transaction refuses a Write, a Copy and a Batch that holds a Write before it sends
// anything. Pool.Write and Pool.Read open one, and FromRaw gives one over a transaction an old
// opener began. Every statement passes the argument rule, as each statement of the pool's own
// transactions does (storeTx).
type Tx interface {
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
	// Class is the class named by this call. A joined transaction keeps its outer connection's
	// accounting class, which can differ.
	Class() Class
	// ReadOnly reports whether a recognized transaction began READ ONLY. An unrecognized raw
	// transaction refuses all operations and reports false.
	ReadOnly() bool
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

func (p *Pool) transact(ctx context.Context, options pgx.TxOptions, fn func(ctx context.Context, tx Tx) error) error {
	class := ClassOf(ctx)
	return TransactRaw(ctx, begins{p}, options, func(ctx context.Context, raw pgx.Tx) error {
		return fn(ctx, &typedTx{raw: raw, class: class, readOnly: options.AccessMode == pgx.ReadOnly})
	})
}

// begins is p as TransactRaw's pool: it begins on p (Pool.BeginRaw), and it is p to a join
// (samePool) and to the log (logOf).
type begins struct{ pool *Pool }

func (b begins) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return b.pool.BeginRaw(ctx, options)
}

func (b begins) PG() *Pool { return b.pool }

// ErrUnrecognizedRawTx refuses a raw transaction whose access mode this layer cannot know.
var ErrUnrecognizedRawTx = errors.New("platform/pg: raw transaction was not opened by this layer")

// FromRaw gives the typed API over a raw transaction, naming class for the call; class does not
// change the connection's accounting. Only a transaction opened by this layer records its mode.
// An unrecognized or nil raw transaction refuses every statement and savepoint before sending.
// In particular, the merge-read slot's bare pgx transaction (store/merge_read_slot.go) is
// unrecognized until that slot opens through the layer's session form.
func FromRaw(tx pgx.Tx, class Class) Tx {
	own, ok := tx.(*storeTx)
	if !ok || own == nil {
		return &typedTx{class: class, unrecognized: true}
	}
	return &typedTx{raw: tx, class: class, readOnly: own.readOnly}
}

// typedTx is Tx over a pgx transaction of this layer, or, unrecognized, over a raw transaction
// FromRaw was given that this layer did not open, which refuses every statement and savepoint.
type typedTx struct {
	raw          pgx.Tx
	class        Class
	readOnly     bool
	unrecognized bool
}

// admit is the one rule a statement, a batch and a copy pass before anything of them is sent. It
// refuses each on a transaction this layer did not open; then for refused, a refusal found before
// (a Statement no constructor made, its constructor's refusal, or a batch's first such); then the
// fact lock (fact) on a connection that does not count in facts; and in a read-only transaction a
// Write or a Copy, naming what was refused.
func (t *typedTx) admit(kind Kind, fact bool, refused error, what string) error {
	switch {
	case t.unrecognized:
		return ErrUnrecognizedRawTx
	case refused != nil:
		return refused
	case fact && !factCounted(t.raw):
		return errFactLockClass
	case t.readOnly && (kind == KindWrite || kind == KindCopy):
		return fmt.Errorf("%w: %s", ErrStatementClass, what)
	default:
		return nil
	}
}

func (t *typedTx) admitStatement(s Statement) error {
	return t.admit(s.kind, s.fact, s.refusal(), s.kind.String())
}

func (t *typedTx) Exec(ctx context.Context, s Statement) (CommandTag, error) {
	if err := t.admitStatement(s); err != nil {
		return CommandTag{}, err
	}
	return t.raw.Exec(ctx, s.sql, s.args...)
}

func (t *typedTx) Query(ctx context.Context, s Statement) (Rows, error) {
	if err := t.admitStatement(s); err != nil {
		return errRows{err}, err
	}
	rows, err := t.raw.Query(ctx, s.sql, s.args...)
	return connless(rows), err
}

func (t *typedTx) QueryRow(ctx context.Context, s Statement) Row {
	if err := t.admitStatement(s); err != nil {
		return errRow{err: err}
	}
	return t.raw.QueryRow(ctx, s.sql, s.args...)
}

func (t *typedTx) SendBatch(ctx context.Context, b *Batch) BatchResults {
	if err := t.admit(b.Kind(), b.fact, b.err, "a batch that holds a write"); err != nil {
		return errBatch{err: err}
	}
	return typedResults{t.raw.SendBatch(ctx, &b.queued)}
}

func (t *typedTx) CopyFrom(ctx context.Context, table Identifier, columns []string, src CopyFromSource) (int64, error) {
	if err := t.admit(KindCopy, false, nil, KindCopy.String()); err != nil {
		return 0, err
	}
	return t.raw.CopyFrom(ctx, table, columns, src)
}

func (t *typedTx) Savepoint(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	if t.unrecognized {
		return ErrUnrecognizedRawTx
	}
	scope := scopeOf(ctx)
	if scope != nil && !scope.writing.Load() {
		scope = nil
	}
	return inSavepoint(ctx, scope, t.raw, func(ctx context.Context, savepoint pgx.Tx) error {
		return fn(ctx, &typedTx{raw: savepoint, class: t.class, readOnly: t.readOnly})
	})
}

func (t *typedTx) Class() Class { return t.class }

func (t *typedTx) ReadOnly() bool { return t.readOnly }

// typedRows is pgx's rows of a typed statement with no connection: a statement sent on Conn would
// pass none of the typed transaction's rules, and a commit sent there would end it.
type typedRows struct{ pgx.Rows }

func (typedRows) Conn() *pgx.Conn { return nil }

func connless(rows pgx.Rows) Rows {
	if rows == nil {
		return nil
	}
	return typedRows{rows}
}

// typedResults is pgx's results of a typed batch, whose rows give no connection (typedRows).
type typedResults struct{ pgx.BatchResults }

func (r typedResults) Query() (Rows, error) {
	rows, err := r.BatchResults.Query()
	return connless(rows), err
}

// errBatch carries a batch's refusal to each read of its results, as errRow carries a row's: no
// statement of the batch was sent.
type errBatch struct{ err error }

func (r errBatch) Exec() (CommandTag, error) { return CommandTag{}, r.err }

func (r errBatch) Query() (Rows, error) { return errRows(r), r.err }

func (r errBatch) QueryRow() Row { return errRow(r) }

func (r errBatch) Close() error { return r.err }

// Tx is nil: the refused batch began no transaction.
func (r errBatch) Tx() pgx.Tx { return nil }

// errRows is a closed result set for a query refused before it was sent.
type errRows struct{ err error }

func (r errRows) Close()                                {}
func (r errRows) Err() error                            { return r.err }
func (r errRows) CommandTag() CommandTag                { return CommandTag{} }
func (r errRows) FieldDescriptions() []FieldDescription { return nil }
func (r errRows) Next() bool                            { return false }
func (r errRows) Scan(...any) error                     { return r.err }
func (r errRows) Values() ([]any, error)                { return nil, r.err }
func (r errRows) RawValues() [][]byte                   { return nil }
func (r errRows) Conn() *pgx.Conn                       { return nil }
func (r errRows) TypeMap() *pgtype.Map                  { return nil }
