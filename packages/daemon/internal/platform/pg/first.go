package pg

import (
	"context"
	"errors"
	"fmt"
)

// ErrFirstUnsent refuses declared first statements (WithFirst) that no opening batch can send: a
// read-only transaction, a transaction that joins an open one, and a transaction of a pool that is
// not this layer's. It is returned before anything is sent.
var ErrFirstUnsent = errors.New("platform/pg: declared first statements can be sent only by a write that begins on this layer")

// firstKey is the context key of a transaction's declared first statements (WithFirst), and in
// the body's context of what they gave (Opened).
type firstKey struct{}

// firstState is what firstKey holds: the statements a caller declared, or, in a body's context,
// the command tag of each.
type firstState struct {
	statements []Statement
	opened     []CommandTag
}

// WithFirst is ctx with statements declared as the first statements of the next write transaction
// that begins on it: the opening batch sends them after BEGIN and the leader gate, and before it
// reads the transaction's id, in one round trip, whichever opener begins it (Pool.Write, or a door
// of the store over Pool.BeginRaw). Each is a Write or a Lock. The body's context carries no
// declaration, so a transaction the body opens or joins does not send them again; it carries what
// they gave instead (Opened). A declaration on a read-only begin, a join, or a pool that is not this
// layer's is refused with ErrFirstUnsent, before anything is sent.
func WithFirst(ctx context.Context, statements ...Statement) context.Context {
	return context.WithValue(ctx, firstKey{}, &firstState{statements: statements})
}

// Opened is, in the body's context of a transaction whose begin sent declared first statements
// (WithFirst), the command tag of each, in the order they were declared; nil elsewhere.
func Opened(ctx context.Context) []CommandTag {
	if state, _ := ctx.Value(firstKey{}).(*firstState); state != nil {
		return state.opened
	}
	return nil
}

// firstOf is the statements ctx declares (WithFirst), nil where it declares none.
func firstOf(ctx context.Context) []Statement {
	if state, _ := ctx.Value(firstKey{}).(*firstState); state != nil {
		return state.statements
	}
	return nil
}

// withOpened is a body's context: ctx without a declaration, and with what the begin's declared
// statements gave. A ctx that holds neither a declaration nor another transaction's tags, under a
// begin that sent nothing, gives ctx itself.
func withOpened(ctx context.Context, opened []CommandTag) context.Context {
	if opened == nil && firstOf(ctx) == nil && Opened(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, firstKey{}, &firstState{opened: opened})
}

// withoutFirst is ctx holding neither a declaration nor a body's tags: the context of work that is
// no part of ctx's transaction (ForConcurrentWorker), such as an outcome read, which a declaration
// would have refused (ErrFirstUnsent), and a worker's own transaction, whose Opened is its own.
func withoutFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstKey{}, (*firstState)(nil))
}

// admitFirst refuses declared statements that are neither a Write nor a Lock, that their
// constructor refused, or that take the fact lock outside class facts (errFactLockClass, as
// TakeLock refuses it).
func admitFirst(statements []Statement, class Class) error {
	for _, s := range statements {
		if err := s.refusal(); err != nil {
			return err
		}
		switch {
		case s.kind != KindWrite && s.kind != KindLock:
			return fmt.Errorf("platform/pg: a declared first statement is a %s or a %s, not a %s", KindWrite, KindLock, s.kind)
		case s.fact && class != ClassFacts:
			return errFactLockClass
		}
	}
	return nil
}
