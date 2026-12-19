package pg

import (
	"errors"
	"fmt"
	"regexp"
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
	// KindLock is an advisory lock that the registry builds from a key (Lock, LockEach, LockEngineKeys).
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

// Statement is one statement of a class: its text and arguments, which only the constructors below
// set, and the class a transaction reads in place of the text. A Statement's zero value is of no
// class, and a transaction refuses it.
//
// Every constructor refuses an argument that is a pgx query rewriter or option (queryOption),
// before it stores the text, because pgx removes such a leading argument and a rewriter replaces
// the statement's SQL, which the layer cannot read. Read, Write and Observe allow pgx.NamedArgs and
// pgx.StrictNamedArgs, which only bind named placeholders the text names; Lock and LockEach refuse
// those too, because registry lock SQL uses positional placeholders. Every constructor builds its
// statement through build, which copies the arguments before they are checked, so a later change to
// the caller's slice reaches no statement: what is sent is what was checked.
type Statement struct {
	kind Kind
	sql  string
	args []any
	// err is a refusal the constructor found, which the transaction returns before it sends anything.
	err error
	// fact is whether the statement takes the fact lock (Lock(KeyApplyFact)), which a transaction
	// sends only when its connection counts in facts, as TakeLock does (errFactLockClass).
	fact bool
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
var errNoClass = errors.New("platform/pg: the statement has no class; build it with Write, Read, Observe, Lock, LockEach or LockEngineKeys")

// Write is a statement that writes: INSERT, UPDATE, DELETE or MERGE, or a SELECT that locks rows.
func Write(sql string, args ...any) Statement { return typed(KindWrite, sql, args) }

// Read is a SELECT that locks no row.
func Read(sql string, args ...any) Statement { return typed(KindRead, sql, args) }

// Observe is a read of the server's own state, such as pg_stat_activity, pg_locks or a setting.
func Observe(sql string, args ...any) Statement { return typed(KindObserve, sql, args) }

// Lock takes key, a transaction key of the registry, with its parameters as bound arguments. A key
// the registry does not hold is refused with ErrUnknownKey, a session key (merge_read, daemon) and
// a count of parameters other than the key's are refused too, each before anything is sent.
func Lock(key Key, params ...any) Statement {
	s := build(KindLock, params, func(params []any) (string, error) { return lockText(key, takeSQL, params) })
	s.fact = s.err == nil && key == KeyApplyFact
	return s
}

// LockEach takes the registry's per-row lock for key, with args bound in its statement.
func LockEach(key Key, args ...any) Statement {
	return build(KindLock, args, func(args []any) (string, error) { return lockText(key, takeEachByKey, args) })
}

// MaxEngineLockKeys bounds the number of keys in one engine lock statement.
const MaxEngineLockKeys = 16

// LockEngineKeys takes the registered engine locks in ascending order of their distinct numeric
// hash IDs. Text ordering alone cannot prevent deadlocks when two key texts share a hash.
func LockEngineKeys(keys []string) Statement {
	return build(KindLock, []any{slices.Clone(keys)}, func(args []any) (string, error) {
		if !registered(KeyEngine) {
			return "", fmt.Errorf("%w: engine", ErrUnknownKey)
		}
		if len(keys) == 0 || len(keys) > MaxEngineLockKeys {
			return "", fmt.Errorf("platform/pg: engine keys must number 1 to MaxEngineLockKeys (%d)", MaxEngineLockKeys)
		}
		return takeEngineKeys, checkLockArgs(KeyEngine, takeEngineKeys, args)
	})
}

// typed is a Write, Read or Observe statement of sql: it takes named-argument binding and refuses
// every other pgx option and rewriter (checkStatementArgs).
func typed(kind Kind, sql string, args []any) Statement {
	return build(kind, args, func(args []any) (string, error) { return sql, checkStatementArgs(args) })
}

// lockText is key's registry statement as text selects it, for a key of the registry whose
// statement binds exactly args (checkLockArgs).
func lockText(key Key, text func(Key) (string, error), args []any) (string, error) {
	if !registered(key) {
		return "", fmt.Errorf("%w: %q", ErrUnknownKey, key.Name())
	}
	sql, err := text(key)
	if err != nil {
		return "", err
	}
	return sql, checkLockArgs(key, sql, args)
}

// build is the one place a constructor's Statement is made. It copies args, then asks text for the
// statement's text against the copy, so the arguments the statement sends are the ones text
// checked. A refusal text returns is kept in the statement, which a transaction returns before it
// sends anything.
func build(kind Kind, args []any, text func(args []any) (string, error)) Statement {
	args = slices.Clone(args)
	sql, err := text(args)
	if err != nil {
		return Statement{kind: kind, err: err}
	}
	return Statement{kind: kind, sql: sql, args: args}
}

func (s Statement) Kind() Kind { return s.kind }

// refusal is what a transaction refuses s for before it sends anything: errNoClass for a Statement
// no constructor made, else the refusal its constructor found, if any.
func (s Statement) refusal() error {
	if s.kind == 0 {
		return errNoClass
	}
	return s.err
}

// registered reports whether key is a key of the registry: the same key, not one with the same
// name or the same text.
func registered(key Key) bool { return key.keyData != nil && slices.Contains(keyTable, key) }

// queryOption reports whether arg is a pgx query rewriter or option that can replace or change the
// statement's SQL. pgx removes such a leading argument before it binds the rest.
func queryOption(arg any) bool {
	switch arg.(type) {
	case pgx.QueryRewriter, pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
		return true
	default:
		return false
	}
}

// checkLockArgs rejects pgx options that can replace or change the registry's statement (including
// NamedArgs, which locks cannot bind), and requires exactly its bound arguments.
func checkLockArgs(key Key, sql string, args []any) error {
	for _, arg := range args {
		if queryOption(arg) {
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
		}
		if queryOption(arg) {
			return fmt.Errorf("%w: %T", ErrStatementArgument, arg)
		}
	}
	return nil
}

var placeholder = regexp.MustCompile(`\$([0-9]+)`)

// placeholders is the highest $n bound by a registry statement.
func placeholders(sql string) int {
	highest := 0
	for _, match := range placeholder.FindAllStringSubmatch(sql, -1) {
		if n, err := strconv.Atoi(match[1]); err == nil {
			highest = max(highest, n)
		}
	}
	return highest
}

// Batch is a list of statements a transaction sends in one round trip (Tx.SendBatch). It is a
// Write when it holds a Write (Kind), and a read-only transaction then refuses it whole. A batch
// that holds the fact lock is refused whole by a transaction whose connection does not count in
// facts. A statement its constructor refused (Lock) is not queued, and the transaction refuses the
// batch whole with that refusal, before it sends anything. Queue queues each statement's text on a
// pgx batch at once, as a pgx batch's caller queues its text.
type Batch struct {
	queued pgx.Batch
	write  bool
	fact   bool
	err    error
}

func (b *Batch) Queue(s Statement) {
	if b.err != nil {
		return
	}
	if err := s.refusal(); err != nil {
		b.err = err
		return
	}
	b.write = b.write || s.kind == KindWrite
	b.fact = b.fact || s.fact
	b.queued.Queue(s.sql, s.args...)
}

func (b *Batch) Kind() Kind {
	if b.write {
		return KindWrite
	}
	return KindBatch
}
