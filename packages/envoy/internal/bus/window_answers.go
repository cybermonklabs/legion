package bus

import (
	"context"
	"sync"
	"time"
)

type answerBook struct {
	mu           sync.Mutex
	stopped      bool
	empty        map[*answerSlot]struct{}
	acknowledged map[<-chan error]time.Time
	halt         context.Context
	halted       context.CancelCauseFunc
	batches      sync.WaitGroup
	writes       sync.WaitGroup
}

type answerSlot struct {
	book    *answerBook
	answer  chan error
	batched bool
}

func (b *answerBook) slot() *answerSlot {
	s := &answerSlot{book: b, answer: make(chan error, 1)}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		s.answer <- ErrWindowStopped
		return s
	}
	b.addLocked(s)
	return s
}

func (b *answerBook) batchSlots(n int) []*answerSlot {
	slots := make([]*answerSlot, n)
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range slots {
		slots[i] = &answerSlot{book: b, answer: make(chan error, 1), batched: true}
		b.addLocked(slots[i])
	}
	return slots
}

func (b *answerBook) addLocked(s *answerSlot) {
	if b.empty == nil {
		b.empty = make(map[*answerSlot]struct{})
	}
	b.empty[s] = struct{}{}
}

func (s *answerSlot) give(read time.Time, err error) {
	b := s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		err = ErrWindowStopped
	}
	b.giveLocked(s, read, err)
}

func (b *answerBook) refuse(refusal error, beforeEnqueue *func()) <-chan error {
	answer := make(chan error, 1)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		refusal = unsentBy(ErrWindowStopped)
	}
	if beforeEnqueue != nil {
		(*beforeEnqueue)()
	}
	answer <- refusal
	return answer
}

func (b *answerBook) cover(slots []*answerSlot, read time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return
	}
	for _, s := range slots {
		b.giveLocked(s, read, nil)
	}
}

func (b *answerBook) endBatch(slots []*answerSlot, outcome BatchOutcome) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		outcome = BatchOutcome{Sent: outcome.Sent, Err: ErrWindowStopped}
	}
	for i, s := range slots {
		b.giveLocked(s, time.Time{}, BatchItemAnswer(i, outcome))
	}
}

func (b *answerBook) giveLocked(s *answerSlot, read time.Time, err error) {
	if _, empty := b.empty[s]; empty {
		delete(b.empty, s)
		if err == nil {
			if b.acknowledged == nil {
				b.acknowledged = make(map[<-chan error]time.Time)
			}
			b.acknowledged[s.answer] = read
		}
		s.answer <- err
	}
}

func (b *answerBook) acknowledgedAt(answer <-chan error) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.acknowledged[answer]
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
	halt := b.haltingLocked()
	b.batches.Add(1)
	ctx, cancel := context.WithCancelCause(parent)
	unhalt := context.AfterFunc(halt, func() { cancel(ErrWindowStopped) })
	return ctx, func() {
		unhalt()
		cancel(nil)
		b.batches.Done()
	}, true
}

func (b *answerBook) halting() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.haltingLocked()
}

func (b *answerBook) haltingLocked() context.Context {
	if b.halt == nil {
		b.halt, b.halted = context.WithCancelCause(context.Background())
	}
	return b.halt
}

func (b *answerBook) stop() {
	b.mu.Lock()
	if !b.stopped {
		b.stopped = true
		if b.halted != nil {
			b.halted(ErrWindowStopped)
		}
	}
	b.mu.Unlock()
	b.writes.Wait()
	b.batches.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.empty {
		if !s.batched {
			b.giveLocked(s, time.Time{}, ErrWindowStopped)
		}
	}
}
