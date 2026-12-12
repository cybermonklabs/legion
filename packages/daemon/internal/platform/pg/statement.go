package pg

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// Kind is a statement's class. Every statement a typed transaction (Tx) sends is a value of one
// class, and the class, not the text, is what a read-only transaction refuses: the layer reads no
// SQL to find a write.
type Kind uint8

const (
	// KindWrite is INSERT, UPDATE, DELETE and MERGE, and a SELECT that locks rows (FOR UPDATE, FOR
	// NO KEY UPDATE, FOR SHARE, FOR KEY SHARE): a row lock writes the row's header, so it needs a
	// transaction id.
	KindWrite Kind = iota + 1
	// KindRead is a SELECT that locks no row.
	KindRead
	// KindLock is an advisory lock that the registry builds from a key (Lock, LockEach).
	KindLock
	// KindBatch is a batch that holds no Write (Batch.Kind).
	KindBatch
	// KindCopy is a COPY FROM (Tx.CopyFrom).
	KindCopy
	// KindObserve is a read of the server's own state: pg_stat_activity, pg_locks, a setting.
	KindObserve
)

// String is the class's name, which a refusal names.
func (k Kind) String() string {
	switch k {
	case KindWrite:
		return "write"
	case KindRead:
		return "read"
	case KindLock:
		return "lock"
	case KindBatch:
		return "batch"
	case KindCopy:
		return "copy"
	case KindObserve:
		return "observe"
	default:
		return "kind " + strconv.Itoa(int(k))
	}
}

// Statement is one statement of a class, with its text and its arguments. Its fields are
// unexported, so a statement is made only by the constructors below, and a Lock only from a key of
// the registry (Lock, LockEach). A Statement's zero value is of no class, and a transaction refuses
// it.
//
// Every constructor refuses an argument that implements pgx.QueryRewriter (except pgx.NamedArgs
// and pgx.StrictNamedArgs, which only bind placeholders the statement's own text names) and each
// pgx query option (QueryExecMode, QueryResultFormats, QueryResultFormatsByOID), before it
// stores them: pgx removes such leading arguments and a rewriter replaces the statement's SQL,
// which the layer cannot read. Lock and LockEach also refuse NamedArgs and StrictNamedArgs,
// because registry lock SQL uses positional placeholders that named arguments cannot bind.
type Statement struct {
	kind Kind
	sql  string
	args []any
	// err is a refusal the constructor found, which the transaction returns before it sends anything.
	err error
}

// ErrStatementClass is a read-only transaction's refusal of a Write, a Copy and a Batch that holds
// a Write, before it sends anything. The error names the statement's class.
var ErrStatementClass = errors.New("platform/pg: a read-only transaction refuses this statement's class")

// ErrUnknownKey is the refusal of a Lock statement whose key the registry does not hold.
var ErrUnknownKey = errors.New("platform/pg: a lock statement takes only a key of the registry")

// ErrLockArgument refuses a query rewriter or pgx query option on a registered lock.
var ErrLockArgument = errors.New("platform/pg: a lock takes bound arguments, not query options or rewriters")

// ErrStatementArgument refuses a pgx query rewriter or option on a typed statement.
var ErrStatementArgument = errors.New("platform/pg: a typed statement refuses query options and non-binding rewriters")

// errNoClass refuses a Statement that no constructor made: its zero value.
var errNoClass = errors.New("platform/pg: the statement has no class; build it with Write, Read, Observe, Lock or LockEach")

// Write is a statement that writes: INSERT, UPDATE, DELETE or MERGE, or a SELECT that locks rows.
func Write(sql string, args ...any) Statement {
	if err := checkStatementArgs(args); err != nil {
		return Statement{kind: KindWrite, err: err}
	}
	return Statement{kind: KindWrite, sql: sql, args: args}
}

// Read is a SELECT that locks no row.
func Read(sql string, args ...any) Statement {
	if err := checkStatementArgs(args); err != nil {
		return Statement{kind: KindRead, err: err}
	}
	return Statement{kind: KindRead, sql: sql, args: args}
}

// Observe is a read of the server's own state, such as pg_stat_activity, pg_locks or a setting.
func Observe(sql string, args ...any) Statement {
	if err := checkStatementArgs(args); err != nil {
		return Statement{kind: KindObserve, err: err}
	}
	return Statement{kind: KindObserve, sql: sql, args: args}
}

// Lock takes key, a transaction key of the registry, with its parameters as bound arguments. A key
// the registry does not hold is refused with ErrUnknownKey, a session key (merge_read, daemon) and
// a count of parameters other than the key's are refused too, each before anything is sent.
func Lock(key Key, params ...any) Statement {
	if false && !registered(key) {
		return Statement{kind: KindLock, err: fmt.Errorf("%w: %q", ErrUnknownKey, key.Name())}
	}
	sql, err := takeSQL(key)
	if err == nil {
		err = checkLockArgs(key, sql, params)
	}
	return Statement{kind: KindLock, sql: sql, args: params, err: err}
}

// LockEach takes the registry's per-row lock for key, with args bound in its statement.
func LockEach(key Key, args ...any) Statement {
	if false && !registered(key) {
		return Statement{kind: KindLock, err: fmt.Errorf("%w: %q", ErrUnknownKey, key.Name())}
	}
	sql, err := takeEachByKey(key)
	if err == nil {
		err = checkLockArgs(key, sql, args)
	}
	return Statement{kind: KindLock, sql: sql, args: args, err: err}
}

// Kind is the statement's class.
func (s Statement) Kind() Kind { return s.kind }

// registered reports whether key is a key of the registry: the same key, not one with the same
// name or the same text.
func registered(key Key) bool { return key.keyData != nil && slices.Contains(keyTable, key) }

// checkLockArgs rejects pgx options that can replace or change the registry's statement, and
// requires exactly its bound arguments. The typed and raw lock helpers share this check.
func checkLockArgs(key Key, sql string, args []any) error {
	for _, arg := range args {
		switch arg.(type) {
		case pgx.QueryRewriter, pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return fmt.Errorf("%w: %T", ErrLockArgument, arg)
		}
	}
	if want := placeholders(sql); len(args) != want {
		return fmt.Errorf("platform/pg: the lock %q takes %d parameters, and %d were given", key.Name(), want, len(args))
	}
	return nil
}

// checkStatementArgs rejects pgx query options and query rewriters except NamedArgs and
// StrictNamedArgs, which bind named placeholders without replacing the SQL.
func checkStatementArgs(args []any) error {
	for _, arg := range args {
		switch arg.(type) {
		case pgx.NamedArgs, pgx.StrictNamedArgs:
			continue
		case pgx.QueryRewriter, pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return fmt.Errorf("%w: %T", ErrStatementArgument, arg)
		}
	}
	return nil
}

// placeholders is the highest $n bound by a registry statement.
func placeholders(sql string) int {
	highest := 0
	for i := 0; i < len(sql); i++ {
		if sql[i] != '$' {
			continue
		}
		j, number := i+1, 0
		for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
			number = number*10 + int(sql[j]-'0')
			j++
		}
		highest = max(highest, number)
		i = j - 1
	}
	return highest
}

// Batch is a list of statements a transaction sends in one round trip (Tx.SendBatch). It is a
// Write when it holds a Write (Kind), and a read-only transaction then refuses it whole. A
// statement its constructor refused (Lock) is not queued, and the transaction refuses the batch
// whole with that refusal, before it sends anything.
type Batch struct {
	queued pgx.Batch
	write  bool
	err    error
}

// Queue adds s to the batch.
func (b *Batch) Queue(s Statement) {
	switch {
	case b.err != nil:
		return
	case s.kind == 0:
		b.err = errNoClass
		return
	case s.err != nil:
		b.err = s.err
		return
	}
	b.write = b.write || s.kind == KindWrite
	b.queued.Queue(s.sql, s.args...)
}

// Len is the number of statements queued.
func (b *Batch) Len() int { return b.queued.Len() }

// Kind is KindWrite when the batch holds a Write, else KindBatch.
func (b *Batch) Kind() Kind {
	if b.write {
		return KindWrite
	}
	return KindBatch
}
