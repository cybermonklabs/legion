package main

import (
	"context"
	"sync"
)

func closedWithin(ctx context.Context, done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-ctx.Done():
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}

type inflight struct {
	mu     sync.Mutex
	n      int
	idle   chan struct{}
	closed bool
}

// Add counts one more piece of work.
func (f *inflight) Add() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addLocked()
}

func (f *inflight) addLocked() {
	if f.n == 0 {
		f.idle = make(chan struct{})
	}
	f.n++
}

// Done counts one piece of work finished. A Done with no work counted is a caller's fault, and it
// panics, as sync.WaitGroup's does: counted on, it would read work still running as finished.
func (f *inflight) Done() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n == 0 {
		panic("inflight: Done with no work counted")
	}
	f.n--
	if f.n == 0 {
		close(f.idle)
	}
}

// Go runs work on a goroutine of its own, counted until it returns.
func (f *inflight) Go(work func()) {
	f.Add()
	go func() {
		defer f.Done()
		work()
	}()
}

// TryGo is Go unless admission has closed, and reports whether it admitted work. Admission and
// the count are one step under the mutex that wait reads the count under. After CloseAdmission
// returns, no new work is admitted through TryGo, and every earlier admission is already counted
// until it returns, even if its goroutine starts later.
func (f *inflight) TryGo(work func()) bool {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return false
	}
	f.addLocked()
	f.mu.Unlock()
	go func() {
		defer f.Done()
		work()
	}()
	return true
}

// CloseAdmission refuses every later TryGo. Add and Go still count work: a caller of those
// answers for its own admission.
func (f *inflight) CloseAdmission() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

// Wait blocks until no work is left.
func (f *inflight) Wait() {
	f.wait(context.Background())
}

func (f *inflight) wait(ctx context.Context) bool {
	f.mu.Lock()
	if f.n == 0 {
		f.mu.Unlock()
		return true
	}
	idle := f.idle
	f.mu.Unlock()
	if closedWithin(ctx, idle) {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n == 0
}
