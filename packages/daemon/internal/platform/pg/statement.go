package pg

import (
	"context"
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
// The text never leaves the constructor as a value: the constructor closes its sender over it
// (textSender), and a transaction sends a statement only through that sender. So the static walk of
// the daemon's SQL (claimwalk) reads each text where the constructor's caller gives it, through
// the closure's binding, as it reads any text a function is given.
type Statement struct {
	kind Kind
	send sender
	// err is a refusal the constructor found, which the transaction returns before it sends anything.
	err error
}

// sender sends a statement's text with its arguments: on q, as Exec, Query or QueryRow, or onto b,
// as one more query of a batch (opQueue).
type sender func(ctx context.Context, op sendOp, q pgx.Tx, b *pgx.Batch) sent

// sendOp is how a sender sends its text.
type sendOp uint8

const (
	opExec sendOp = iota
	opQuery
	opQueryRow
	opQueue
)

// sent is what a sender's send gave: the command tag of an Exec, the rows of a Query, the row of a
// QueryRow, and the error of an Exec or a Query.
type sent struct {
	tag  CommandTag
	rows Rows
	row  Row
	err  error
}

// textSender is the sender of sql with args.
func textSender(sql string, args []any) sender {
	return func(ctx context.Context, op sendOp, q pgx.Tx, b *pgx.Batch) sent {
		switch op {
		case opExec:
			tag, err := q.Exec(ctx, sql, args...)
			return sent{tag: tag, err: err}
		case opQuery:
			rows, err := q.Query(ctx, sql, args...)
			return sent{rows: rows, err: err}
		case opQueryRow:
			return sent{row: q.QueryRow(ctx, sql, args...)}
		default:
			b.Queue(sql, args...)
			return sent{}
		}
	}
}

// ErrStatementClass is a read-only transaction's refusal of a Write, a Copy and a Batch that holds
// a Write, before it sends anything. The error names the statement's class.
var ErrStatementClass = errors.New("platform/pg: a read-only transaction refuses this statement's class")

// ErrUnknownKey is the refusal of a Lock statement whose key the registry does not hold.
var ErrUnknownKey = errors.New("platform/pg: a lock statement takes only a key of the registry")

// errNoClass refuses a Statement that no constructor made: its zero value.
var errNoClass = errors.New("platform/pg: the statement has no class; build it with Write, Read, Observe, Lock or LockEach")

// Write is a statement that writes: INSERT, UPDATE, DELETE or MERGE, or a SELECT that locks rows.
func Write(sql string, args ...any) Statement {
	return Statement{kind: KindWrite, send: textSender(sql, args)}
}

// Read is a SELECT that locks no row.
func Read(sql string, args ...any) Statement {
	return Statement{kind: KindRead, send: textSender(sql, args)}
}

// Observe is a read of the server's own state, such as pg_stat_activity, pg_locks or a setting.
func Observe(sql string, args ...any) Statement {
	return Statement{kind: KindObserve, send: textSender(sql, args)}
}

// Lock takes key, a transaction key of the registry, with its parameters as bound arguments. A key
// the registry does not hold is refused with ErrUnknownKey, a session key (merge_read, daemon) and
// a count of parameters other than the key's are refused too, each before anything is sent.
func Lock(key Key, params ...any) Statement {
	if !registered(key) {
		return Statement{kind: KindLock, err: fmt.Errorf("%w: %q", ErrUnknownKey, key.Name())}
	}
	sql, err := takeSQL(key)
	if err == nil {
		err = takesParams(key, sql, len(params))
	}
	return Statement{kind: KindLock, send: textSender(sql, params), err: err}
}

// MaxEngineLockKeys bounds the number of keys in one engine lock statement.
const MaxEngineLockKeys = 16

// LockEngineKeys takes the registered engine locks in ascending order of their distinct numeric
// hash IDs. Text ordering alone cannot prevent deadlocks when two key texts share a hash.
func LockEngineKeys(keys []string) Statement {
	if !registered(KeyEngine) {
		return Statement{kind: KindLock, err: fmt.Errorf("%w: engine", ErrUnknownKey)}
	}
	if len(keys) == 0 || len(keys) > MaxEngineLockKeys {
		return Statement{kind: KindLock, err: fmt.Errorf("platform/pg: engine keys must number 1 to MaxEngineLockKeys (%d)", MaxEngineLockKeys)}
	}
	return Statement{kind: KindLock, send: textSender(takeEngineKeys, []any{keys})}
}

// LockEach takes key over column of each row that from selects, with args bound in from: one of the
// selections the registry knows (the outbox's lifecycle and catch-up locks over outbox.issue).
func LockEach(key Key, column, from string, args ...any) Statement {
	if !registered(key) {
		return Statement{kind: KindLock, err: fmt.Errorf("%w: %q", ErrUnknownKey, key.Name())}
	}
	sql, err := takeEachSQL(key, column, from)
	if err == nil {
		err = takesParams(key, sql, len(args))
	}
	return Statement{kind: KindLock, send: textSender(sql, args), err: err}
}

// Kind is the statement's class.
func (s Statement) Kind() Kind { return s.kind }

// registered reports whether key is a key of the registry: the same key, not one with the same
// name or the same text.
func registered(key Key) bool { return key.keyData != nil && slices.Contains(keyTable, key) }

// takesParams refuses a lock statement given another number of parameters than its text binds.
func takesParams(key Key, sql string, given int) error {
	if want := placeholders(sql); given != want {
		return fmt.Errorf("platform/pg: the lock %q takes %d parameters, and %d were given", key.Name(), want, given)
	}
	return nil
}

// placeholder is a bound parameter of a statement's text.
var placeholder = regexp.MustCompile(`\$([0-9]+)`)

// placeholders is the highest $n that sql binds.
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
// Write when it holds a Write (Kind), and a read-only transaction then refuses it whole. A
// statement its constructor refused (Lock) is not queued, and the transaction refuses the batch
// whole with that refusal, before it sends anything. Queue queues each statement's text on a pgx
// batch at once, through the statement's sender.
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
	s.send(context.Background(), opQueue, nil, &b.queued)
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
