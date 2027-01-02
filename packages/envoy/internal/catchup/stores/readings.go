package stores

import (
	"context"
	"time"
)

const readingEvery = 50 * time.Millisecond

type readings[T any] struct {
	current *sharedReading[T]
	next    *sharedReading[T]
	running bool
	began   time.Time
}

type sharedReading[T any] struct {
	done       chan struct{}
	store      *Store
	ctx        context.Context
	wait       time.Duration
	got        T
	err        error
	unanswered bool
	waiters    int
}

type readWith[T any] func(ctx context.Context, s *Store) (T, error)

func (r *sharedReading[T]) sharesConnectionWith(s *Store) bool { return r.store.conns == s.conns }

func nextReading[T any](ctx context.Context, s *Store, of *readings[T], every time.Duration, read readWith[T]) (T, error) {
	ctx, cancel := snapshotLimit(ctx)
	defer cancel()
	for wait := infoWait; ; wait = infoAgainWait {
		if err := ctx.Err(); err != nil {
			var none T
			return none, err
		}
		s.places.snapshotMu.Lock()
		reading := of.queue(ctx, s, wait, every, read)
		s.places.snapshotMu.Unlock()
		got, err := reading.await(ctx)
		if err == nil || ctx.Err() != nil || (!reading.unanswered && reading.sharesConnectionWith(s)) {
			return got, err
		}
	}
}

func (of *readings[T]) queue(ctx context.Context, s *Store, wait, every time.Duration, read readWith[T]) *sharedReading[T] {
	if of.next == nil {
		of.next = &sharedReading[T]{done: make(chan struct{}), store: s, ctx: context.WithoutCancel(ctx)}
		if !of.running {
			of.running = true
			go of.run(s.places, every, read)
		}
	}
	of.next.wait = max(of.next.wait, wait)
	of.next.waiters++
	return of.next
}

func (of *readings[T]) run(p *Places, every time.Duration, read readWith[T]) {
	p.snapshotMu.Lock()
	for of.next != nil {
		if rest := every - time.Since(of.began); rest > 0 {
			p.snapshotMu.Unlock()
			time.Sleep(rest)
			p.snapshotMu.Lock()
		}
		reading := of.next
		of.next, of.current = nil, reading
		if reading.waiters == 0 {
			reading.err = context.Canceled
			close(reading.done)
			of.current = nil
			continue
		}
		of.began = time.Now()
		p.snapshotMu.Unlock()
		if every > 0 {
			go of.ask(p, reading, read)
		} else {
			of.ask(p, reading, read)
		}
		p.snapshotMu.Lock()
	}
	of.running = false
	p.snapshotMu.Unlock()
}

func (of *readings[T]) ask(p *Places, reading *sharedReading[T], read readWith[T]) {
	ctx, cancel := context.WithTimeout(reading.ctx, reading.wait)
	deadline, _ := ctx.Deadline()
	got, err := read(ctx, reading.store)
	unanswered := silent(err, deadline)
	cancel()
	p.snapshotMu.Lock()
	defer p.snapshotMu.Unlock()
	reading.got, reading.err, reading.unanswered = got, err, unanswered
	close(reading.done)
	if of.current == reading {
		of.current = nil
	}
}

func (r *sharedReading[T]) await(ctx context.Context) (T, error) {
	defer func() {
		r.store.places.snapshotMu.Lock()
		r.waiters--
		r.store.places.snapshotMu.Unlock()
	}()
	select {
	case <-r.done:
		return r.got, r.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}
