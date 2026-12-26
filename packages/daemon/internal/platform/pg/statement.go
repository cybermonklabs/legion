package pg

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

type Kind uint8

const (
	KindWrite Kind = iota + 1
	KindRead
	KindLock
	KindBatch
	KindCopy
	KindObserve
)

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

type Statement struct {
	kind Kind
	sql  string
	args []any
	err  error
}

var ErrStatementClass = errors.New("platform/pg: a read-only transaction refuses this statement's class")

var ErrUnknownKey = errors.New("platform/pg: a lock statement takes only a key of the registry")

var ErrLockArgument = errors.New("platform/pg: a lock takes bound arguments, not query options or rewriters")

var ErrStatementArgument = errors.New("platform/pg: a typed statement refuses query options and non-binding rewriters")

var errNoClass = errors.New("platform/pg: the statement has no class; build it with Write, Read, Observe, Lock, LockEach or LockEngineKeys")

func Write(sql string, args ...any) Statement { return typed(KindWrite, sql, args) }

func Read(sql string, args ...any) Statement { return typed(KindRead, sql, args) }

func Observe(sql string, args ...any) Statement { return typed(KindObserve, sql, args) }

func Lock(key Key, params ...any) Statement {
	return build(KindLock, params, func(params []any) (string, error) { return lockText(key, takeSQL, params) })
}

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

func typed(kind Kind, sql string, args []any) Statement {
	return build(kind, args, func(args []any) (string, error) { return sql, checkStatementArgs(args) })
}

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

func build(kind Kind, args []any, text func(args []any) (string, error)) Statement {
	args = slices.Clone(args)
	sql, err := text(args)
	if err != nil {
		return Statement{kind: kind, err: err}
	}
	return Statement{kind: kind, sql: sql, args: args}
}

func (s Statement) Kind() Kind { return s.kind }

func (s Statement) refusal() error {
	if s.kind == 0 {
		return errNoClass
	}
	return s.err
}

func registered(key Key) bool { return key.keyData != nil && slices.Contains(keyTable, key) }

func queryOption(arg any) bool {
	switch arg.(type) {
	case pgx.QueryRewriter, pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
		return true
	default:
		return false
	}
}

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

func placeholders(sql string) int {
	highest := 0
	for _, match := range placeholder.FindAllStringSubmatch(sql, -1) {
		if n, err := strconv.Atoi(match[1]); err == nil {
			highest = max(highest, n)
		}
	}
	return highest
}

type Batch struct {
	queued pgx.Batch
	write  bool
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
	b.queued.Queue(s.sql, s.args...)
}

func (b *Batch) Kind() Kind {
	if b.write {
		return KindWrite
	}
	return KindBatch
}
