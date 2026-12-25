package api

import (
	"context"
	"sync"
)

type Detached struct {
	mu      sync.Mutex
	closing bool
	running sync.WaitGroup
}

func (d *Detached) start() bool {
	if d == nil {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return false
	}
	d.running.Add(1)
	return true
}

func (d *Detached) done() {
	if d != nil {
		d.running.Done()
	}
}

func (d *Detached) Wait(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	d.closing = true
	d.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		d.running.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
