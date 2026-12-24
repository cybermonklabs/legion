package pg

import (
	"context"
	"errors"
	"fmt"
)

var ErrFirstUnsent = errors.New("platform/pg: declared first statements can be sent only by a write that begins on this layer")

type firstKey struct{}

type firstState struct {
	statements []Statement
	opened     []CommandTag
}

func WithFirst(ctx context.Context, statements ...Statement) context.Context {
	return context.WithValue(ctx, firstKey{}, &firstState{statements: statements})
}

func Opened(ctx context.Context) []CommandTag {
	if state := firstStateOf(ctx); state != nil {
		return state.opened
	}
	return nil
}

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

func withOpened(ctx context.Context, opened []CommandTag) context.Context {
	if opened == nil {
		if state := firstStateOf(ctx); state == nil || (state.statements == nil && state.opened == nil) {
			return ctx
		}
	}
	return context.WithValue(ctx, firstKey{}, &firstState{opened: opened})
}

func withoutFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstKey{}, (*firstState)(nil))
}

func admitFirst(statements []Statement) error {
	for _, s := range statements {
		if err := s.refusal(); err != nil {
			return err
		}
		if s.kind != KindWrite && s.kind != KindLock {
			return fmt.Errorf("platform/pg: a declared first statement is a %s or a %s, not a %s", KindWrite, KindLock, s.kind)
		}
	}
	return nil
}
