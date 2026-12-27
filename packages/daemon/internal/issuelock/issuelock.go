package issuelock

import (
	"context"
	"sync"
	"sync/atomic"
)

type Locks struct {
	Waiting func(issue string)

	mu    sync.Mutex
	locks map[string]*lock
}

type lock struct {
	sync.Mutex
	users     int
	accepting bool
}

func (l *Locks) Lock(issue string) (unlock func()) {
	return l.take(issue, false)
}

type ownerKey struct{}

type owner struct {
	locks    *Locks
	issue    string
	released atomic.Bool
}

// LockContext lets the protected operation use TryLock without taking its own lock again.
func (l *Locks) LockContext(ctx context.Context, issue string) (context.Context, func()) {
	release := l.Lock(issue)
	held := &owner{locks: l, issue: issue}
	return context.WithValue(ctx, ownerKey{}, held), func() {
		held.released.Store(true)
		release()
	}
}

// TryLock never waits behind an operation that could be waiting for the caller.
func (l *Locks) TryLock(ctx context.Context, issue string) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	if held, ok := ctx.Value(ownerKey{}).(*owner); ok && held.locks == l &&
		held.issue == issue && !held.released.Load() {
		return func() {}, true
	}
	held := l.reference(issue)
	if !held.TryLock() {
		l.releaseReference(issue, held, false)
		return nil, false
	}
	return l.unlock(issue, held), true
}

func (l *Locks) Accept(issue string) (unlock func()) {
	return l.take(issue, true)
}

func (l *Locks) Accepting(issue string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	held, ok := l.locks[issue]
	return ok && held.accepting
}

func (l *Locks) take(issue string, accepting bool) func() {
	if l == nil {
		return func() {}
	}
	held := l.reference(issue)
	if !held.TryLock() {
		if l.Waiting != nil {
			l.Waiting(issue)
		}
		held.Lock()
	}
	l.mu.Lock()
	held.accepting = accepting
	l.mu.Unlock()
	return l.unlock(issue, held)
}

func (l *Locks) reference(issue string) *lock {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*lock{}
	}
	held, ok := l.locks[issue]
	if !ok {
		held = &lock{}
		l.locks[issue] = held
	}
	held.users++
	l.mu.Unlock()
	return held
}

func (l *Locks) unlock(issue string, held *lock) func() {
	return func() {
		l.releaseReference(issue, held, true)
		held.Unlock()
	}
}

func (l *Locks) releaseReference(issue string, held *lock, owns bool) {
	l.mu.Lock()
	if owns {
		held.accepting = false
	}
	if held.users--; held.users == 0 {
		delete(l.locks, issue)
	}
	l.mu.Unlock()
}
