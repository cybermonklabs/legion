package treelock

import (
	"context"
	"sync"
)

type Hooks struct {
	AfterTake func(ctx context.Context, scope Scope, roots []string) error
}

var hookState struct {
	sync.RWMutex
	hooks Hooks
}

type afterTakeError struct{ err error }

func (e afterTakeError) Error() string { return e.err.Error() }
func (e afterTakeError) Unwrap() error { return e.err }

func runAfterTake(ctx context.Context, scope Scope, roots []string) error {
	hookState.RLock()
	hook := hookState.hooks.AfterTake
	hookState.RUnlock()
	if hook == nil {
		return nil
	}
	if err := hook(ctx, scope, roots); err != nil {
		return afterTakeError{err}
	}
	return nil
}
