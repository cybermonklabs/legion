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

func (f *inflight) Go(work func()) {
	f.Add()
	go func() {
		defer f.Done()
		work()
	}()
}

func (f *inflight) TryAdd() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.addLocked()
	}
	return !f.closed
}

func (f *inflight) TryGo(work func()) bool {
	if !f.TryAdd() {
		return false
	}
	go func() {
		defer f.Done()
		work()
	}()
	return true
}

func (f *inflight) CloseAdmission() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func (f *inflight) Wait() {
	f.wait(context.Background())
}

func (f *inflight) none() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n == 0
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
