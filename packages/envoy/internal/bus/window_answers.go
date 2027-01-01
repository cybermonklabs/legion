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
	runs    map[*batchRun]struct{}
}

type batchRun struct {
	sender    context.Context
	slots     []*answerSlot
	handedOff int
	finish    func(BatchOutcome)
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

func (s *answerSlot) give(err error) {
	b := s.book
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		err = ErrWindowStopped
	}
	b.giveLocked(s, err)
}

func (b *answerBook) refuse(refusal error, hooks *windowTestHooks) <-chan error {
	answer := make(chan error, 1)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		refusal = unsentBy(ErrWindowStopped)
	}
	hooks.beforeRefusalEnqueueForTest()
	answer <- refusal
	return answer
}

func (b *answerBook) cover(slots []*answerSlot) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return
	}
	for _, s := range slots {
		b.giveLocked(s, nil)
	}
}

func (b *answerBook) endBatch(slots []*answerSlot, outcome BatchOutcome) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		outcome = BatchOutcome{Sent: outcome.Sent, Err: ErrWindowStopped}
	}
	for i, s := range slots {
		b.giveLocked(s, BatchItemAnswer(i, outcome))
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

func (b *answerBook) startRun(run *batchRun) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runs == nil {
		b.runs = make(map[*batchRun]struct{})
	}
	b.runs[run] = struct{}{}
}

func (b *answerBook) endRun(run *batchRun) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runs, run)
}

func (b *answerBook) handOff(run *batchRun) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return false
	}
	run.handedOff++
	return true
}

func (b *answerBook) leaveLocked(run *batchRun) (stay func() bool) {
	outcome := BatchOutcome{Sent: run.handedOff, Err: ErrWindowStopped}
	for _, s := range run.slots {
		if _, empty := b.empty[s]; !empty {
			outcome.Stored++
		}
	}
	return context.AfterFunc(run.sender, func() { run.finish(outcome) })
}

func (b *answerBook) stop() {
	b.mu.Lock()
	if !b.stopped {
		b.stopped = true
		if b.halted != nil {
			b.halted(ErrWindowStopped)
		}
	}
	stays := make([]func() bool, 0, len(b.runs))
	for run := range b.runs {
		stays = append(stays, b.leaveLocked(run))
	}
	b.mu.Unlock()
	b.writes.Wait()
	b.batches.Wait()
	for _, stay := range stays {
		stay()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.empty {
		if !s.batched {
			b.giveLocked(s, ErrWindowStopped)
		}
	}
}
