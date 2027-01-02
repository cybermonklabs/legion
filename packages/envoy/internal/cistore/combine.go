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
	queue  []*pendingMutation
	vacant bool
	out    int
}

type pendingMutation struct {
	mutate   func(*State) bool
	decision Decision
	suite    string
	status   string
	note     string
	heldOnly bool
	ctx      context.Context
	end      time.Time
	done     chan combineOutcome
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
	own.end = s.clock.Now().Add(RecordWait)
	if end, ends := ctx.Deadline(); ends && end.Before(own.end) {
		own.end = end
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	own.ctx = ctx
	key := Key(owner, repo, number, sha)
	s.combineMu.Lock()
	c := s.combiners[key]
	if c == nil {
		c = &keyCombiner{vacant: true}
		s.combiners[key] = c
	}
	writer := c.vacant
	c.vacant = false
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
	if err := s.awaitGap(ctx, key, c); err != nil {
		s.combineMu.Lock()
		s.passLeadLocked(key, c, own)
		s.combineMu.Unlock()
		s.testHooks.queueChanged(key)
		return false, err
	}
	changed, takesPending, err := s.writeBatch(ctx, key, c, own, State{Owner: owner, Repo: repo, Number: number, SHA: sha, RunsWhole: true})
	if takesPending {
		if lost := s.takePendingJobs(ctx, owner, repo, number, sha); lost != nil && err == nil && bus.LockHeld(ctx) {
			err = lost
		}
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
		c.vacant = false
		c.queue[s.nextLead(c.queue)].done <- combineOutcome{lead: true}
		return
	}
	c.vacant = true
	if c.out == 0 {
		delete(s.combiners, key)
	}
}

func (s *Store) nextLead(queue []*pendingMutation) int {
	whole := s.clock.Now().Add(recordBudget)
	most := 0
	for i, pending := range queue {
		if !pending.end.Before(whole) {
			return i
		}
		if pending.end.After(queue[most].end) {
			most = i
		}
	}
	return most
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

func (s *Store) awaitGap(ctx context.Context, key string, c *keyCombiner) error {
	s.combineMu.Lock()
	gap := s.gaps[key]
	firstEnd := slices.MinFunc(c.queue, func(a, b *pendingMutation) int { return a.end.Compare(b.end) }).end
	s.combineMu.Unlock()
	left := firstEnd.Add(-recordBudget).Sub(s.clock.Now())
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

func (s *Store) writeBatch(ctx context.Context, key string, c *keyCombiner, own *pendingMutation, identity State) (ownChanged, takesPending bool, err error) {
	s.combineMu.Lock()
	b := batch{combiner: c}
	var turns []*pendingMutation
	for _, pending := range c.queue {
		if pending.turn() {
			turns = append(turns, pending)
		} else {
			b.pending = append(b.pending, pending)
		}
	}
	b.changed = make([]bool, len(b.pending))
	c.queue = turns
	s.combineMu.Unlock()
	s.testHooks.queueChanged(key)
	var written error
	defer func() {
		recovered := recover()
		if recovered != nil {
			written = fmt.Errorf("cistore: record write panicked: %v", recovered)
		}
		s.combineMu.Lock()
		var handedBack []*pendingMutation
		for i, pending := range b.pending {
			switch {
			case pending == own:
			case b.gaveUp && pending.ctx.Err() == nil:
				handedBack = append(handedBack, pending)
			default:
				changed, failed := b.answer(i, written)
				pending.done <- combineOutcome{err: failed, changed: changed}
			}
		}
		c.queue = append(handedBack, c.queue...)
		if b.letGo {
			c.out--
		}
		if !b.letGo || c.vacant {
			s.handOverLocked(key, c)
		}
		s.combineMu.Unlock()
		s.testHooks.queueChanged(key)
		if recovered != nil {
			panic(recovered)
		}
	}()
	written = s.write(ctx, identity, &b)
	ownChanged, err = b.answer(slices.Index(b.pending, own), written)
	return ownChanged, b.mayHaveCreated || b.short && written == nil && own.note != pendingJobsNote, err
}

func (s *Store) answerLockHolders(b *batch, err error) {
	if b.combiner == nil {
		return
	}
	s.combineMu.Lock()
	defer s.combineMu.Unlock()
	for i := len(b.pending) - 1; i >= 0; i-- {
		pending := b.pending[i]
		if pending.ctx == nil || !bus.LockHeld(pending.ctx) {
			continue
		}
		changed, failed := b.answer(i, err)
		pending.done <- combineOutcome{err: failed, changed: changed}
		b.pending = slices.Delete(b.pending, i, i+1)
		b.changed = slices.Delete(b.changed, i, i+1)
	}
}

func (s *Store) letRoleGo(key string, b *batch) {
	if b.combiner == nil || b.letGo {
		return
	}
	s.combineMu.Lock()
	b.combiner.out++
	b.letGo = true
	s.handOverLocked(key, b.combiner)
	s.combineMu.Unlock()
	s.testHooks.queueChanged(key)
}

func (s *Store) retakeRole(ctx context.Context, key string, b *batch) bool {
	c := b.combiner
	if c == nil || !b.letGo {
		return true
	}
	s.combineMu.Lock()
	if c.vacant {
		c.vacant, c.out, b.letGo = false, c.out-1, false
		s.combineMu.Unlock()
		return true
	}
	end, _ := ctx.Deadline()
	turn := &pendingMutation{ctx: ctx, end: end, done: make(chan combineOutcome, 1)}
	c.queue = append(c.queue, turn)
	s.combineMu.Unlock()
	s.testHooks.queueChanged(key)
	select {
	case <-turn.done:
	case <-ctx.Done():
		_, _ = s.leave(key, c, turn, ctx.Err())
		return false
	}
	s.combineMu.Lock()
	c.queue = slices.DeleteFunc(c.queue, func(p *pendingMutation) bool { return p == turn })
	c.out, b.letGo = c.out-1, false
	s.combineMu.Unlock()
	s.testHooks.queueChanged(key)
	return true
}

type batch struct {
	combiner        *keyCombiner
	pending         []*pendingMutation
	changed         []bool
	mayHaveCreated  bool
	written         bool
	gaveUp          bool
	wasOverflowed   bool
	fitHeadEvidence bool
	letGo           bool
	short           bool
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
