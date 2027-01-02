package core

import (
	"context"
	"errors"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var errSharedReadStopped = errors.New("dispatch: the server is stopping and starts no new shared read")

// LaterRead shares one read among the callers that ask for it at about the same time. An answer never comes from a read
// that began before its caller asked: callers that ask while a read runs all wait for the one that begins after it. So at
// most one read runs, and at most one more is owed, whatever the number of callers.
type LaterRead[T any] struct {
	mu      sync.Mutex
	running bool
	next    *laterAnswer[T]
}

type laterAnswer[T any] struct {
	done  chan struct{}
	value T
	err   error
}

// Get returns the answer of a read that begins after the call. A caller whose ctx ends stops waiting, and the read goes on
// for the others. So read holds no context of its caller's, and bounds itself. The read counts on work, and once work is
// stopped, a caller who would start one gets an error at once.
func (l *LaterRead[T]) Get(ctx context.Context, work *duty.Work, read func() (T, error)) (T, error) {
	l.mu.Lock()
	if l.next == nil {
		l.next = &laterAnswer[T]{done: make(chan struct{})}
	}
	answer := l.next
	if !l.running {
		l.running = work.Go(func() { l.run(read) })
	}
	var none T
	if !l.running {
		l.next = nil
		l.mu.Unlock()
		return none, errSharedReadStopped
	}
	l.mu.Unlock()
	select {
	case <-answer.done:
		return answer.value, answer.err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

func (l *LaterRead[T]) run(read func() (T, error)) {
	for {
		l.mu.Lock()
		answer := l.next
		l.next, l.running = nil, answer != nil
		l.mu.Unlock()
		if answer == nil {
			return
		}
		answer.value, answer.err = read()
		close(answer.done)
	}
}
