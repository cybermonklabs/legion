package pg

import (
	"context"
	"errors"
	"fmt"
)

// ErrFirstUnsent refuses declared first statements (WithFirst) where the opening batch may
// not send them: a read-only transaction, a join, a pool that is not this layer's, or a scoped
// transaction that must take its barrier before caller statements. Nothing is sent.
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
// they gave instead (Opened). A declaration on a read-only transaction, a join, a different
// transaction layer, or the scoped barrier runner is refused before anything is sent (ErrFirstUnsent).
// On an observed pool, an opening batch may contain at most one lock. The
// shared leader lock counts toward that limit (ErrBatchLockLimit).
func WithFirst(ctx context.Context, statements ...Statement) context.Context {
	return context.WithValue(ctx, firstKey{}, &firstState{statements: statements})
}

// Opened is, in the body's context of a transaction whose begin sent declared first statements
// (WithFirst), the command tag of each, in the order they were declared; nil elsewhere.
func Opened(ctx context.Context) []CommandTag {
	if state := firstStateOf(ctx); state != nil {
		return state.opened
	}
	return nil
}

// FirstDeclared reports whether ctx declares first statements for the next transaction.
func FirstDeclared(ctx context.Context) bool { return firstOf(ctx) != nil }

// firstOf is the statements ctx declares (WithFirst), nil where it declares none.
func firstOf(ctx context.Context) []Statement {
	if state := firstStateOf(ctx); state != nil {
		return state.statements
	}
	return nil
}

func firstStateOf(ctx context.Context) *firstState {
	state, _ := ctx.Value(firstKey{}).(*firstState)
	return state
}

// withOpened is a body's context: ctx without a declaration, and with what the begin's declared
// statements gave. A ctx that holds neither a declaration nor another transaction's tags, under a
// begin that sent nothing, gives ctx itself.
func withOpened(ctx context.Context, opened []CommandTag) context.Context {
	if opened == nil {
		if state := firstStateOf(ctx); state == nil || (state.statements == nil && state.opened == nil) {
			return ctx
		}
	}
	return context.WithValue(ctx, firstKey{}, &firstState{opened: opened})
}

// withoutFirst is ctx holding neither a declaration nor a body's tags: the context of work that is
// no part of ctx's transaction (ForConcurrentWorker), such as an outcome read, which a declaration
// would have refused (ErrFirstUnsent), and a worker's own transaction, whose Opened is its own.
func withoutFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstKey{}, (*firstState)(nil))
}

func admitFirst(statements []Statement, observeLocks, gated bool) error {
	hasLock := gated
	for _, s := range statements {
		if err := s.refusal(); err != nil {
			return err
		}
		if s.kind != KindWrite && s.kind != KindLock {
			return fmt.Errorf("platform/pg: a declared first statement is a %s or a %s, not a %s", KindWrite, KindLock, s.kind)
		}
		if observeLocks && s.take.key != (Key{}) {
			if hasLock {
				return ErrBatchLockLimit
			}
			hasLock = true
		}
	}
	return nil
}
