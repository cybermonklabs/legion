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
	Query(ctx context.Context, s Statement) (Rows, error)
	QueryRow(ctx context.Context, s Statement) Row
	SendBatch(ctx context.Context, b *Batch) BatchResults
	CopyFrom(ctx context.Context, table Identifier, columns []string, src CopyFromSource) (int64, error)
	Savepoint(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error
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
	return TransactRaw(ctx, begins{p}, options, func(ctx context.Context, raw pgx.Tx) error {
		return fn(ctx, &typedTx{raw: raw, readOnly: options.AccessMode == pgx.ReadOnly})
	})
}

type begins struct{ pool *Pool }

func (b begins) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return b.pool.BeginRaw(ctx, options)
}

func (b begins) PG() *Pool { return b.pool }

// ErrUnrecognizedRawTx refuses a raw transaction whose access mode this layer cannot know.
var ErrUnrecognizedRawTx = errors.New("platform/pg: raw transaction was not opened by this layer")

// FromRaw gives the typed API over a raw transaction. Only a transaction opened by this layer
// records its mode; an unrecognized or nil one refuses every statement and savepoint before
// sending.
//
// class is the class the call names, which dispatch://INFRA-8409/spec gives this call; it never
// changes the connection's accounting, and nothing reads it yet.
func FromRaw(tx pgx.Tx, class Class) Tx {
	own, ok := tx.(*storeTx)
	if !ok || own == nil {
		return &typedTx{unrecognized: true}
	}
	return &typedTx{raw: tx, readOnly: own.readOnly}
}

type typedTx struct {
	raw          pgx.Tx
	readOnly     bool
	unrecognized bool
}

func (t *typedTx) admit(kind Kind, refused error, what string) error {
	switch {
	case t.unrecognized:
		return ErrUnrecognizedRawTx
	case refused != nil:
		return refused
	case t.readOnly && (kind == KindWrite || kind == KindCopy):
		return fmt.Errorf("%w: %s", ErrStatementClass, what)
	default:
		return nil
	}
}

func (t *typedTx) admitStatement(s Statement) error {
	return t.admit(s.kind, s.refusal(), s.kind.String())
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
	if err := t.admit(b.Kind(), b.err, "a batch that holds a write"); err != nil {
		return errBatch{err: err}
	}
	return typedResults{t.raw.SendBatch(ctx, &b.queued)}
}

func (t *typedTx) CopyFrom(ctx context.Context, table Identifier, columns []string, src CopyFromSource) (int64, error) {
	if err := t.admit(KindCopy, nil, KindCopy.String()); err != nil {
		return 0, err
	}
	return t.raw.CopyFrom(ctx, table, columns, src)
}

func (t *typedTx) Savepoint(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	if t.unrecognized {
		return ErrUnrecognizedRawTx
	}
	return Savepoint(ctx, t.raw, func(ctx context.Context, savepoint pgx.Tx) error {
		return fn(ctx, &typedTx{raw: savepoint, readOnly: t.readOnly})
	})
}

func (t *typedTx) ReadOnly() bool { return t.readOnly }

type typedRows struct{ rows pgx.Rows }

func (typedRows) Conn() *pgx.Conn { return nil }

func (r typedRows) Close()                                { r.rows.Close() }
func (r typedRows) Err() error                            { return r.rows.Err() }
func (r typedRows) CommandTag() CommandTag                { return r.rows.CommandTag() }
func (r typedRows) FieldDescriptions() []FieldDescription { return r.rows.FieldDescriptions() }
func (r typedRows) Next() bool                            { return r.rows.Next() }
func (r typedRows) Scan(dest ...any) error                { return r.rows.Scan(dest...) }
func (r typedRows) Values() ([]any, error)                { return r.rows.Values() }
func (r typedRows) RawValues() [][]byte                   { return r.rows.RawValues() }
func (r typedRows) TypeMap() *pgtype.Map                  { return r.rows.TypeMap() }

func connless(rows pgx.Rows) Rows {
	if rows == nil {
		return nil
	}
	return typedRows{rows}
}

type typedResults struct{ results pgx.BatchResults }

func (r typedResults) Query() (Rows, error) {
	rows, err := r.results.Query()
	return connless(rows), err
}

func (r typedResults) Exec() (CommandTag, error) { return r.results.Exec() }
func (r typedResults) QueryRow() Row             { return r.results.QueryRow() }
func (r typedResults) Close() error              { return r.results.Close() }
func (r typedResults) Tx() pgx.Tx                { return r.results.Tx() }

type errBatch struct{ err error }

func (r errBatch) Exec() (CommandTag, error) { return CommandTag{}, r.err }

func (r errBatch) Query() (Rows, error) { return errRows(r), r.err }

func (r errBatch) QueryRow() Row { return errRow(r) }

func (r errBatch) Close() error { return r.err }

// Tx is nil: the refused batch began no transaction.
func (r errBatch) Tx() pgx.Tx { return nil }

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
