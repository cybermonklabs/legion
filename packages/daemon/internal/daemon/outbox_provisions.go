package daemon

import (
	"context"
	"sync"
)

const provisionConcurrency = 16

type provisionLocks struct {
	mu     sync.Mutex
	slots  chan struct{}
	issues keyedLocks
	stores cloneLocks
}

func (p *provisionLocks) slot(ctx context.Context) (func(), error) {
	p.mu.Lock()
	if p.slots == nil {
		p.slots = make(chan struct{}, provisionConcurrency)
	}
	slots := p.slots
	p.mu.Unlock()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu     sync.Mutex
	users  int
	across sync.Locker
}

func (l *keyedLock) Lock() {
	l.mu.Lock()
	if l.across != nil {
		l.across.Lock()
	}
}

func (l *keyedLock) Unlock() {
	if l.across != nil {
		l.across.Unlock()
	}
	l.mu.Unlock()
}

func (k *keyedLocks) take(key string) (*keyedLock, func()) {
	return k.takeAcross(key, nil)
}

func (k *keyedLocks) takeAcross(key string, across func(key string) sync.Locker) (*keyedLock, func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	lock := k.locks[key]
	if lock == nil {
		lock = &keyedLock{}
		if across != nil {
			lock.across = across(key)
		}
		k.locks[key] = lock
	}
	lock.users++
	return lock, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if lock.users--; lock.users == 0 {
			delete(k.locks, key)
		}
	}
}

type cloneLocks struct{ keyedLocks }

func (c *cloneLocks) take(clone string, across func(clone string) sync.Locker) (*keyedLock, func()) {
	return c.takeAcross(clone, across)
}
