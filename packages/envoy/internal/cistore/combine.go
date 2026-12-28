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
	mutate      func(*State) bool
	status      string
	note        string
	heldOnly    bool
	pendingJobs bool
	done        chan combineOutcome
}

func (p *pendingMutation) givesWay() bool {
	return p.status != "" || p.note != ""
}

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
	c, outcome := s.takeLead(ctx, key, own)
	if !outcome.lead {
		return outcome.changed, outcome.err
	}
	changed, takesPending, err := s.writeBatch(ctx, key, c, own, State{Owner: owner, Repo: repo, Number: number, SHA: sha, RunsWhole: true})
	if takesPending {
		if lost := s.takePendingJobs(ctx, owner, repo, number, sha); lost != nil && err == nil && bus.LockHeld(ctx) {
			err = lost
		}
	}
	return changed, err
}

func (s *Store) takeLead(ctx context.Context, key string, own *pendingMutation) (*keyCombiner, combineOutcome) {
	s.combineMu.Lock()
	c := s.combiners[key]
	first := c == nil
	if first {
		c = &keyCombiner{}
		s.combiners[key] = c
	}
	c.queue = append(c.queue, own)
	s.combineMu.Unlock()
	s.queueChanged(key)
	if first {
		return c, combineOutcome{lead: true}
	}
	var outcome combineOutcome
	select {
	case outcome = <-own.done:
	case <-ctx.Done():
		changed, err := s.leave(key, c, own, ctx.Err())
		return c, combineOutcome{changed: changed, err: err}
	}
	if err := ctx.Err(); outcome.lead && err != nil {
		s.combineMu.Lock()
		s.passLeadLocked(key, c, own)
		s.combineMu.Unlock()
		s.queueChanged(key)
		return c, combineOutcome{err: err}
	}
	return c, outcome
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

func (s *Store) writeBatch(ctx context.Context, key string, c *keyCombiner, own *pendingMutation, identity State) (ownChanged, takesPending bool, err error) {
	s.combineMu.Lock()
	n := slices.IndexFunc(c.queue, (*pendingMutation).turn)
	if n < 0 {
		n = len(c.queue)
	}
	b := batch{combiner: c, pending: slices.Clone(c.queue[:n]), changed: make([]bool, n)}
	c.queue = slices.Delete(c.queue, 0, n)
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
		if b.combiner != nil {
			s.handOverLocked(key, b.combiner)
		}
		s.combineMu.Unlock()
		if recovered != nil {
			panic(recovered)
		}
	}()
	written = s.write(ctx, identity, &b)
	ownChanged, err = b.answer(slices.Index(b.pending, own), written)
	return ownChanged, b.created || b.short && written == nil && !own.pendingJobs, err
}

func (s *Store) letRoleGo(key string, b *batch) {
	s.combineMu.Lock()
	s.handOverLocked(key, b.combiner)
	b.combiner = nil
	s.combineMu.Unlock()
	s.queueChanged(key)
}

func (s *Store) retakeRole(ctx context.Context, key string, b *batch) bool {
	turn := &pendingMutation{done: make(chan combineOutcome, 1)}
	c, outcome := s.takeLead(ctx, key, turn)
	if !outcome.lead {
		return false
	}
	s.combineMu.Lock()
	c.queue = slices.Delete(c.queue, 0, 1)
	b.combiner = c
	s.combineMu.Unlock()
	s.queueChanged(key)
	return true
}

type batch struct {
	combiner *keyCombiner
	pending  []*pendingMutation
	changed  []bool
	created  bool
	short    bool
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
