package bus

import (
	"context"
	"sync"
)

type answerBook struct {
	mu      sync.Mutex
	stopped bool
	empty   map[*answerSlot]struct{}
	halt    context.Context
	halted  context.CancelCauseFunc
	batches sync.WaitGroup
	writes  sync.WaitGroup
}

type answerSlot struct {
	book   *answerBook
	answer chan error
}

func (b *answerBook) slot() *answerSlot {
	s := &answerSlot{book: b, answer: make(chan error, 1)}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		s.answer <- ErrWindowStopped
		return s
	}
	if b.empty == nil {
		b.empty = make(map[*answerSlot]struct{})
	}
	b.empty[s] = struct{}{}
	return s
}

func (s *answerSlot) give(err error) {
	b := s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	b.giveLocked(s, err)
}

func (b *answerBook) give(slots []*answerSlot, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range slots {
		b.giveLocked(s, err)
	}
}

func (b *answerBook) giveLocked(s *answerSlot, err error) {
	if _, empty := b.empty[s]; empty {
		delete(b.empty, s)
		s.answer <- err
	}
}

func (b *answerBook) write() (written func(), open bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return nil, false
	}
	b.writes.Add(1)
	return b.writes.Done, true
}

func (b *answerBook) isStopped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopped
}

func (b *answerBook) batch(parent context.Context) (ctx context.Context, end func(), started bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return nil, nil, false
	}
	if b.halt == nil {
		b.halt, b.halted = context.WithCancelCause(context.Background())
	}
	b.batches.Add(1)
	ctx, cancel := context.WithCancelCause(parent)
	unhalt := context.AfterFunc(b.halt, func() { cancel(ErrWindowStopped) })
	return ctx, func() {
		unhalt()
		cancel(nil)
		b.batches.Done()
	}, true
}

func (b *answerBook) stop() {
	b.mu.Lock()
	if !b.stopped {
		b.stopped = true
		for s := range b.empty {
			s.answer <- ErrWindowStopped
		}
		b.empty = nil
		if b.halted != nil {
			b.halted(ErrWindowStopped)
		}
	}
	b.mu.Unlock()
	b.writes.Wait()
	b.batches.Wait()
}
