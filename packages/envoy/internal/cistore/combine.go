package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
)

type keyCombiner struct {
	queue []*pendingMutation
}

type pendingMutation struct {
	mutate   func(*State) bool
	status   string
	note     string
	heldOnly bool
	done     chan combineOutcome
}

func (p *pendingMutation) givesWay() bool {
	return p.status != "" || p.note != ""
}

// turn reports whether p is a writer's turn rather than a caller's mutation.
func (p *pendingMutation) turn() bool { return p.mutate == nil }

type combineOutcome struct {
	err     error
	lead    bool
	changed bool
}

func (s *Store) update(ctx context.Context, owner, repo, number, sha, status string, mutate func(*State) bool) (changed bool, err error) {
	return s.updateWith(ctx, owner, repo, number, sha, &pendingMutation{mutate: mutate, status: status, done: make(chan combineOutcome, 1)})
}

func (s *Store) updateHeld(ctx context.Context, owner, repo, number, sha, status string, mutate func(*State) bool) (changed bool, err error) {
	return s.updateWith(ctx, owner, repo, number, sha, &pendingMutation{mutate: mutate, status: status, heldOnly: true, done: make(chan combineOutcome, 1)})
}

func (s *Store) updateWith(ctx context.Context, owner, repo, number, sha string, own *pendingMutation) (changed bool, err error) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	key := Key(owner, repo, number, sha)
	s.combineMu.Lock()
	c := s.combiners[key]
	writer := c == nil
	if writer {
		c = &keyCombiner{}
		s.combiners[key] = c
	}
	c.queue = append(c.queue, own)
	s.combineMu.Unlock()
	s.queueChanged(key)
	if !writer {
		var outcome combineOutcome
		select {
		case outcome = <-own.done:
		case <-ctx.Done():
			return s.leave(key, c, own, ctx.Err())
		}
		if !outcome.lead {
			return outcome.changed, outcome.err
		}
		if err := ctx.Err(); err != nil {
			s.combineMu.Lock()
			s.passLeadLocked(key, c, own)
			s.combineMu.Unlock()
			s.queueChanged(key)
			return false, err
		}
	}
	changed, created, err := s.writeBatch(ctx, key, c, own, State{Owner: owner, Repo: repo, Number: number, SHA: sha, RunsWhole: true})
	if created {
		s.takePendingJobs(ctx, owner, repo, number, sha)
	}
	return changed, err
}

func (s *Store) leave(key string, c *keyCombiner, own *pendingMutation, cause error) (bool, error) {
	s.combineMu.Lock()
	select {
	case outcome := <-own.done:
		if !outcome.lead {
			s.combineMu.Unlock()
			return outcome.changed, outcome.err
		}
		s.passLeadLocked(key, c, own)
	default:
		c.queue = slices.DeleteFunc(c.queue, func(p *pendingMutation) bool { return p == own })
	}
	s.combineMu.Unlock()
	s.queueChanged(key)
	return false, cause
}

func (s *Store) passLeadLocked(key string, c *keyCombiner, own *pendingMutation) {
	c.queue = slices.DeleteFunc(c.queue, func(p *pendingMutation) bool { return p == own })
	s.handOverLocked(key, c)
}

func (s *Store) handOverLocked(key string, c *keyCombiner) {
	if len(c.queue) > 0 {
		c.queue[0].done <- combineOutcome{lead: true}
		return
	}
	delete(s.combiners, key)
}

func (s *Store) queueChanged(key string) {
	if s.queueHook != nil {
		s.queueHook(key)
	}
}

func (s *Store) writeBatch(ctx context.Context, key string, c *keyCombiner, own *pendingMutation, identity State) (ownChanged, created bool, err error) {
	b := batch{role: &writerRole{s: s, key: key, c: c, held: true}}
	s.combineMu.Lock()
	b.take(c)
	s.combineMu.Unlock()
	s.queueChanged(key)
	var written error
	defer func() {
		recovered := recover()
		if recovered != nil {
			written = fmt.Errorf("cistore: record write panicked: %v", recovered)
		}
		s.combineMu.Lock()
		for i, pending := range b.pending {
			if pending != own {
				changed, failed := b.answer(i, written)
				pending.done <- combineOutcome{err: failed, changed: changed}
			}
		}
		if b.role.held {
			s.handOverLocked(key, b.role.c)
		}
		s.combineMu.Unlock()
		if recovered != nil {
			panic(recovered)
		}
	}()
	written = s.write(ctx, identity, &b)
	ownChanged, err = b.answer(slices.Index(b.pending, own), written)
	return ownChanged, b.created, err
}

// writerRole is the role of writing one record as the write of a batch holds it (writeBatch):
// from the batch's take to the write's end, but across a wait of the write's for its connection,
// which it lets go and takes back (write). c is the record's combiner while the role is held.
type writerRole struct {
	s    *Store
	key  string
	c    *keyCombiner
	held bool
}

// letGo hands the role over as the end of a write does (handOverLocked), with the write's batch
// not yet answered, so a caller queued behind the write is not held by its wait for the
// connection: it writes a batch of its own meanwhile.
func (r *writerRole) letGo() {
	r.s.combineMu.Lock()
	r.s.handOverLocked(r.key, r.c)
	r.held = false
	r.s.combineMu.Unlock()
	r.s.queueChanged(r.key)
}

// retake takes the role back for b within ctx: at once where no write holds it, and otherwise
// through a turn queued behind the callers already waiting, which the write holding the role names
// the next writer as it names a caller (handOverLocked). Named, it takes into b the callers queued
// behind its turn, as a batch's take does. It reports false when ctx ended first, holding nothing
// and leaving the queue as leave leaves it.
func (r *writerRole) retake(ctx context.Context, b *batch) bool {
	turn := &pendingMutation{done: make(chan combineOutcome, 1)}
	r.s.combineMu.Lock()
	c := r.s.combiners[r.key]
	if c == nil {
		c = &keyCombiner{}
		r.s.combiners[r.key] = c
		r.c, r.held = c, true
		r.s.combineMu.Unlock()
		return true
	}
	c.queue = append(c.queue, turn)
	r.s.combineMu.Unlock()
	r.s.queueChanged(r.key)
	named := false
	select {
	case <-turn.done:
		named = true
	case <-ctx.Done():
	}
	r.s.combineMu.Lock()
	if !named {
		select {
		case <-turn.done:
			r.s.passLeadLocked(r.key, c, turn)
		default:
			c.queue = slices.DeleteFunc(c.queue, func(p *pendingMutation) bool { return p == turn })
		}
		r.s.combineMu.Unlock()
		r.s.queueChanged(r.key)
		return false
	}
	c.queue = slices.DeleteFunc(c.queue, func(p *pendingMutation) bool { return p == turn })
	b.take(c)
	r.c, r.held = c, true
	r.s.combineMu.Unlock()
	r.s.queueChanged(r.key)
	return true
}

type batch struct {
	pending []*pendingMutation
	changed []bool
	// role is the role of writing the record, which the batch's write holds (writeBatch).
	role    *writerRole
	created bool
}

// take moves into b the callers queued in c up to the first turn (writerRole.retake), which no
// batch carries, in arrival order. combineMu must be held.
func (b *batch) take(c *keyCombiner) {
	n := slices.IndexFunc(c.queue, (*pendingMutation).turn)
	if n < 0 {
		n = len(c.queue)
	}
	if b.pending == nil && n == len(c.queue) {
		b.pending, c.queue = c.queue, nil
	} else {
		b.pending = append(b.pending, c.queue[:n]...)
		c.queue = slices.Delete(c.queue, 0, n)
	}
	b.changed = make([]bool, len(b.pending))
}

func (b *batch) apply(st *State, statuses, stored bool) bool {
	changed := false
	for i, pending := range b.pending {
		b.changed[i] = (statuses || !pending.givesWay()) && (stored || !pending.heldOnly) && pending.mutate(st)
		changed = changed || b.changed[i]
	}
	return changed
}

func (b *batch) hasHeldOnlyMutation() bool {
	return slices.ContainsFunc(b.pending, func(pending *pendingMutation) bool { return pending.heldOnly })
}

func (b *batch) statuses() []string {
	return b.changedNames(func(p *pendingMutation) string { return p.status })
}

func (b *batch) notes() []string {
	return b.changedNames(func(p *pendingMutation) string { return p.note })
}

func (b *batch) changedNames(name func(*pendingMutation) string) []string {
	var names []string
	for i, pending := range b.pending {
		if n := name(pending); n != "" && b.changed[i] {
			names = append(names, n)
		}
	}
	return names
}

func (b *batch) answer(i int, err error) (bool, error) {
	if err != nil && b.pending[i].givesWay() && errors.Is(err, bus.ErrTooLarge) {
		return false, nil
	}
	return err == nil && b.changed[i], err
}
