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
	// ReadOnly reports whether a recognized transaction began READ ONLY. An unrecognized raw
	// transaction refuses all operations and reports false.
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
	readOnly := options.AccessMode == pgx.ReadOnly
	counted := !readOnly && !CommitScoped(ctx) && !declaresWrite(firstOf(ctx))
	var wrote bool
	err := TransactRaw(ctx, begins{p}, options, func(ctx context.Context, raw pgx.Tx) error {
		return fn(ctx, &typedTx{raw: raw, readOnly: readOnly, wrote: &wrote})
	})
	if err == nil && counted && !wrote {
		p.noteWroteNothing(ClassOf(ctx))
	}
	return err
}

// declaresWrite reports whether statements, a transaction's declared first statements, hold a
// Write.
func declaresWrite(statements []Statement) bool {
	return slices.ContainsFunc(statements, func(s Statement) bool { return s.kind == KindWrite })
}

// noteWroteNothing counts a write transaction of class that committed with no write statement,
// and logs it once for each calling stack of the pool (refusalSites.unseen): a write transaction
// takes an id and a commit record whether it writes or not, so its work belongs in a read-only one.
func (p *Pool) noteWroteNothing(class Class) {
	counter, name := p.counts.of(class)
	counter.wroteNothing.Add(1)
	if p.wroteNothing.unseen() {
		p.logger().Warn("legion: a write transaction committed with no write statement; open it read-only",
			"class", name, "stack", string(debug.Stack()))
	}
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
	return &typedTx{raw: tx, readOnly: own.readOnly, wrote: new(bool)}
}

// typedTx is Tx over a pgx transaction of this layer, or, unrecognized, over a raw transaction
// FromRaw was given that this layer did not open, which refuses every statement and savepoint.
// wrote, shared with its savepoints, records whether the transaction sent a Write, a Batch holding
// a Write, or a Copy.
type typedTx struct {
	raw          pgx.Tx
	readOnly     bool
	unrecognized bool
	wrote        *bool
}

// admit is the one rule a statement, a batch and a copy pass before anything of them is sent. A
// Write or a Copy it admits, a Batch that holds a Write among them, is recorded as sent.
func (t *typedTx) admit(kind Kind, refused error, what string) error {
	writes := kind == KindWrite || kind == KindCopy
	switch {
	case t.unrecognized:
		return ErrUnrecognizedRawTx
	case refused != nil:
		return refused
	case t.readOnly && writes:
		return fmt.Errorf("%w: %s", ErrStatementClass, what)
	}
	if writes {
		*t.wrote = true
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
	if s.take.key != (Key{}) {
		return s.take.exec(ctx, t.raw, s.sql, s.args)
	}
	return t.raw.Exec(ctx, s.sql, s.args...)
}

func (t *typedTx) Query(ctx context.Context, s Statement) (Rows, error) {
	if err := t.admitStatement(s); err != nil {
		return errRows{err}, err
	}
	if s.take.key != (Key{}) {
		scope := scopeFor(ctx, t.raw)
		if s.take.each || scope != nil {
			wait := scope.Wait(s.take.key.Label())
			rows, err := t.raw.Query(ctx, s.sql, s.args...)
			return connless(observeLockRows(rows, err, s, wait)), err
		}
	}
	rows, err := t.raw.Query(ctx, s.sql, s.args...)
	return connless(rows), err
}

func (t *typedTx) QueryRow(ctx context.Context, s Statement) Row {
	if err := t.admitStatement(s); err != nil {
		return errRow{err: err}
	}
	if s.take.key != (Key{}) {
		scope := scopeFor(ctx, t.raw)
		if s.take.each || scope != nil {
			wait := scope.Wait(s.take.key.Label())
			return &lockRow{row: t.raw.QueryRow(ctx, s.sql, s.args...), wait: wait, statement: s}
		}
	}
	return t.raw.QueryRow(ctx, s.sql, s.args...)
}

func (t *typedTx) SendBatch(ctx context.Context, b *Batch) BatchResults {
	if err := t.admit(b.Kind(), b.err, "a batch that holds a write"); err != nil {
		return errBatch{err: err}
	}
	results := t.raw.SendBatch(ctx, &b.queued)
	if len(b.locks) != 0 {
		if scope := scopeFor(ctx, t.raw); b.projectsIssue || scope != nil {
			results = &lockBatchResults{BatchResults: results, scope: scope, locks: b.locks}
		}
	}
	return typedResults{results}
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
		return fn(ctx, &typedTx{raw: savepoint, readOnly: t.readOnly, wrote: t.wrote})
	})
}

func (t *typedTx) ReadOnly() bool { return t.readOnly }

func (t *typedTx) Xid() string {
	if own, ok := t.raw.(*storeTx); ok && own != nil {
		return own.xid
	}
	return ""
}

// typedRows is pgx's rows of a typed statement, which give no connection: a statement sent on one
// would pass none of the typed transaction's rules, and a commit sent there ends the transaction.
// The rows are an unexported field, not an embedded one, so that reflection over the value reaches
// no connection either; every other method of pgx.Rows is forwarded.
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

// typedResults is pgx's results of a typed batch, whose rows give no connection (typedRows), in an
// unexported field for the same reason.
type typedResults struct{ results pgx.BatchResults }

func (r typedResults) Query() (Rows, error) {
	rows, err := r.results.Query()
	return connless(rows), err
}

func (r typedResults) Exec() (CommandTag, error) { return r.results.Exec() }
func (r typedResults) QueryRow() Row             { return r.results.QueryRow() }
func (r typedResults) Close() error              { return r.results.Close() }
func (r typedResults) Tx() pgx.Tx                { return r.results.Tx() }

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
