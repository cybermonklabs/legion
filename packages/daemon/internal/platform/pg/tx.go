package pg

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type Tx interface {
	Exec(ctx context.Context, s Statement) (CommandTag, error)
	Query(ctx context.Context, s Statement) (Rows, error)
	QueryRow(ctx context.Context, s Statement) Row
	SendBatch(ctx context.Context, b *Batch) BatchResults
	CopyFrom(ctx context.Context, table Identifier, columns []string, src CopyFromSource) (int64, error)
	Savepoint(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error
	ReadOnly() bool
	Xid() string
}

type Isolation uint8

const (
	ReadCommitted Isolation = iota
	RepeatableRead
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

func (p *Pool) Write(ctx context.Context, fn func(ctx context.Context, tx Tx) error) error {
	return p.transact(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

// WriteRow scans the write's single result before committing. The transaction
// opening records the ID used to settle a lost commit reply.
func (p *Pool) WriteRow(ctx context.Context, s Statement, dest any) error {
	if s.kind != KindWrite {
		return fmt.Errorf("%w: WriteRow needs a write, got %s", ErrStatementClass, s.kind)
	}
	return p.Write(ctx, func(ctx context.Context, tx Tx) error {
		return tx.QueryRow(ctx, s).Scan(dest)
	})
}

func (p *Pool) Read(ctx context.Context, iso Isolation, fn func(ctx context.Context, tx Tx) error) error {
	level, err := iso.level()
	if err != nil {
		return err
	}
	return p.transact(ctx, pgx.TxOptions{IsoLevel: level, AccessMode: pgx.ReadOnly}, fn)
}

func (p *Pool) transact(ctx context.Context, options pgx.TxOptions, fn func(ctx context.Context, tx Tx) error) error {
	track := options.AccessMode != pgx.ReadOnly && !CommitScoped(ctx) && !declaresWrite(firstOf(ctx))
	var tracked *storeTx
	err := TransactRaw(ctx, typedBegins{begins{p}}, options, func(ctx context.Context, raw pgx.Tx) error {
		tx := wrapTyped(raw)
		if track && tx.raw != nil {
			tracked = tx.raw
			tracked.writeTracker = &tracked.wrote
		}
		return fn(ctx, tx)
	})
	if err == nil && tracked != nil && !tracked.wrote {
		p.noteWroteNothing(ClassOf(ctx))
	}
	return err
}

func declaresWrite(statements []Statement) bool {
	return slices.ContainsFunc(statements, func(s Statement) bool { return s.kind == KindWrite })
}

func (p *Pool) noteWroteNothing(class Class) {
	counter, name := p.counts.of(class)
	counter.wroteNothing.Add(1)
	if p.wroteNothing.unseen() {
		p.logger().Warn("legion: a write transaction committed with no write statement; open it read-only",
			"class", name, "stack", string(debug.Stack()))
	}
}

type begins struct{ pool *Pool }

func (b begins) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return b.pool.BeginRaw(ctx, options)
}

func (b begins) PG() *Pool { return b.pool }

type typedBegins struct{ begins }

var ErrUnrecognizedRawTx = errors.New("platform/pg: raw transaction was not opened by this layer")

func FromRaw(tx pgx.Tx, class Class) Tx { return wrapTyped(tx) }

func wrapTyped(tx pgx.Tx) *typedTx {
	own, _ := tx.(*storeTx)
	return &typedTx{raw: own}
}

type typedTx struct{ raw *storeTx }

func (t *typedTx) admit(kind Kind, refused error, what string) error {
	writes := kind == KindWrite || kind == KindCopy
	switch {
	case t.raw == nil:
		return ErrUnrecognizedRawTx
	case refused != nil:
		return refused
	case t.raw.readOnly && writes:
		return fmt.Errorf("%w: %s", ErrStatementClass, what)
	}
	if writes && t.raw.writeTracker != nil {
		*t.raw.writeTracker = true
	}
	return nil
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
	if t.raw == nil {
		return ErrUnrecognizedRawTx
	}
	return Savepoint(ctx, t.raw, func(ctx context.Context, savepoint pgx.Tx) error {
		return fn(ctx, wrapTyped(savepoint))
	})
}

func (t *typedTx) ReadOnly() bool { return t.raw != nil && t.raw.readOnly }

func (t *typedTx) Xid() string {
	if t.raw != nil {
		return t.raw.xid
	}
	return ""
}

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
