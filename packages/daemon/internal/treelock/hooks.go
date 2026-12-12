package treelock

import (
	"context"
	"sync"
)

// Hooks are test seams called after a transaction takes its barrier and keys.
type Hooks struct {
	AfterTake func(ctx context.Context, scope Scope, roots []string) error
}

var hookState struct {
	sync.RWMutex
	hooks Hooks
}

func UseHooks(h Hooks) func() {
	hookState.Lock()
	previous := hookState.hooks
	hookState.hooks = h
	hookState.Unlock()
	return func() {
		hookState.Lock()
		hookState.hooks = previous
		hookState.Unlock()
	}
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
