package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	gapFactor = 3
	maxGap    = recordBudget / 2
)

type keyCombiner struct {
	queue []*pendingMutation
}

type pendingMutation struct {
	mutate   func(*State) bool
	decision Decision
	suite    string
	status   string
	note     string
	heldOnly bool
	done     chan combineOutcome
}

func (p *pendingMutation) givesWay() bool {
	return p.status != "" || p.note != ""
}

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
	lastBudget := s.clock.Now().Add(RecordWait - recordBudget)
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
	s.testHooks.queueChanged(key)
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
	}
	if err := s.awaitGap(ctx, key, lastBudget); err != nil {
		s.combineMu.Lock()
		s.passLeadLocked(key, c, own)
		s.combineMu.Unlock()
		s.testHooks.queueChanged(key)
		return false, err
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
	s.testHooks.queueChanged(key)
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

func (s *Store) openGap(key string, took time.Duration) {
	if s.gaps == nil || took <= 0 {
		return
	}
	gap := make(chan struct{})
	s.combineMu.Lock()
	s.gaps[key] = gap
	s.combineMu.Unlock()
	s.clock.AfterFunc(min(gapFactor*took, maxGap), func() {
		s.combineMu.Lock()
		if s.gaps[key] == gap {
			delete(s.gaps, key)
		}
		s.combineMu.Unlock()
		close(gap)
	})
}

func (s *Store) awaitGap(ctx context.Context, key string, lastBudget time.Time) error {
	s.combineMu.Lock()
	gap := s.gaps[key]
	s.combineMu.Unlock()
	if end, ends := ctx.Deadline(); ends && end.Add(-recordBudget).Before(lastBudget) {
		lastBudget = end.Add(-recordBudget)
	}
	left := lastBudget.Sub(s.clock.Now())
	if gap == nil || left <= 0 {
		return ctx.Err()
	}
	timer := s.clock.NewTimer(left)
	defer timer.Stop()
	s.testHooks.waitsForGap(key)
	select {
	case <-gap:
	case <-timer.C():
	case <-ctx.Done():
	}
	return ctx.Err()
}

func (s *Store) writeBatch(ctx context.Context, key string, c *keyCombiner, own *pendingMutation, identity State) (ownChanged, created bool, err error) {
	s.combineMu.Lock()
	b := batch{pending: c.queue, changed: make([]bool, len(c.queue))}
	c.queue = nil
	s.combineMu.Unlock()
	s.testHooks.queueChanged(key)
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
		s.handOverLocked(key, c)
		s.combineMu.Unlock()
		if recovered != nil {
			panic(recovered)
		}
	}()
	written = s.write(ctx, identity, &b)
	ownChanged, err = b.answer(slices.Index(b.pending, own), written)
	return ownChanged, b.created, err
}

type batch struct {
	pending         []*pendingMutation
	changed         []bool
	created         bool
	written         bool
	wasOverflowed   bool
	fitHeadEvidence bool
}

func (b *batch) apply(st *State, statuses, stored bool) bool {
	changed := false
	for i, pending := range b.pending {
		pending.decision = ""
		b.changed[i] = (statuses || !pending.givesWay()) && (stored || !pending.heldOnly) && pending.mutate(st)
		changed = changed || b.changed[i]
	}
	return changed
}

func (b *batch) heldOnly() bool {
	return !slices.ContainsFunc(b.pending, func(pending *pendingMutation) bool { return !pending.heldOnly })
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
	if err != nil {
		b.pending[i].decision = ""
	}
	if err != nil && b.pending[i].givesWay() && errors.Is(err, bus.ErrTooLarge) && (!b.wasOverflowed || !b.changed[i]) {
		return false, nil
	}
	return err == nil && b.changed[i], err
}
