package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
)

// keyCombiner queues one record's pending mutations while one of their callers writes a batch. A
// record has a combiner exactly while a writer holds the role of writing it (writerRole), or while
// a caller it named the next writer has yet to start.
type keyCombiner struct {
	queue []*pendingMutation
}

// pendingMutation is one caller's mutation and the channel that tells it the outcome: the error of
// the write that carried it, or that it now writes the next batch itself. The channel receives at
// most one message, so a send never blocks. status is the context of the commit status the
// mutation records (recordStatus), and empty for a check run's or a check suite's: at the record's
// bounds a status gives way (write). heldOnly is a held write's (Store.RecordHeld, updateHeld),
// which a write applies to a record it read and to no new one (batch.apply). One with no mutate
// is a writer's turn (writerRole.retake): a writer that let the role go waits there to be named
// the next writer, and no batch carries it.
type pendingMutation struct {
	mutate   func(*State) bool
	status   string
	heldOnly bool
	done     chan combineOutcome
}

// turn reports whether p is a writer's turn rather than a caller's mutation.
func (p *pendingMutation) turn() bool { return p.mutate == nil }

type combineOutcome struct {
	err     error
	lead    bool
	changed bool
}

// update folds mutate into the record of one commit. Every check of a head writes that one record,
// and a check_run burst is many concurrent webhooks, so concurrent calls for a record are combined:
// one caller at a time writes, applying every mutation queued when its write starts, in arrival
// order, in one compare-and-swap, and every caller in that batch returns the write's outcome; the
// first caller that queued during the write then writes the next batch. A write waiting for its
// connection lets the writer's role go across that wait and takes it back after (writerRole), so
// a caller queued behind it writes a batch of its own meanwhile. Written one at a time, N
// concurrent observations cost O(N) rounds in which every writer decodes, hashes and re-encodes the
// whole record and only one wins, and the last ones run out of the budget. Each mutation's own
// rules still decide whether it applies, so a batch leaves the record as the same mutations written
// one at a time in that order would, except that generation advances once for the write that
// changed the record rather than once per observation: it still strictly increases whenever the
// snapshot changes.
//
// A caller waits within ctx and RecordWait, whichever ends first: in the queue (leave), and for the
// KV calls of the batch it writes (write), so every caller in a batch shares the bound of the
// caller writing it. That wait is armed on the store's clock (Store.clock), so a test hands a
// clocktest.Fake and moves it past RecordWait rather than waiting the wait out.
//
// changed answers whether this caller's own mutation changed the record, which writeBatch's own
// answers below are. A caller whose write failed, and one whose write was refused for bounds
// (write answers boundsRefusal's error while still writing the record marked Overflowed), changed
// nothing it meant to either, so changed is false whenever err is non-nil. A commit status the
// bounds refused changed nothing and failed nothing either, whatever the bounds did with the
// batch it rode (batch.answer); a write that failed for another cause fails it too.
//
// status is the context of the commit status mutate records, and empty for a check run or a check
// suite (pendingMutation).
func (s *Store) update(ctx context.Context, owner, repo, number, sha, status string, mutate func(*State) bool) (changed bool, err error) {
	return s.updateWith(ctx, owner, repo, number, sha, &pendingMutation{mutate: mutate, status: status, done: make(chan combineOutcome, 1)})
}

func (s *Store) updateHeld(ctx context.Context, owner, repo, number, sha string, mutate func(*State) bool) (changed bool, err error) {
	return s.updateWith(ctx, owner, repo, number, sha, &pendingMutation{mutate: mutate, heldOnly: true, done: make(chan combineOutcome, 1)})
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
		// Named the next writer as ctx ended: a write under an ended ctx would fail the whole batch.
		if err := ctx.Err(); err != nil {
			s.combineMu.Lock()
			s.passLeadLocked(key, c, own)
			s.combineMu.Unlock()
			s.queueChanged(key)
			return false, err
		}
	}
	return s.writeBatch(ctx, key, c, own, State{Owner: owner, Repo: repo, Number: number, SHA: sha})
}

// leave ends the wait of a queued caller whose ctx ended, returning cause unless the write that
// carried its mutation had already answered. Under combineMu it finds its caller in one of three
// places. Answered: the write's error, and whether that write changed the record for this caller,
// are returned. Named the next writer: the role goes to the next caller queued, or with none the
// combiner goes, so no caller waits on a writer that never starts. Still queued: it leaves the
// queue, so no write carries the mutation. Otherwise the mutation is in the batch being written
// now, which may still land it after cause is returned (write says why that is safe); a caller
// answered cause changed nothing it can report, so it reports none.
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
	// queueHook hears of this now that combineMu is let go, whether or not the queue changed: a
	// caller still queued, or named the next writer, left it, but one whose mutation writeBatch had
	// already taken into the batch being written was not in it, and the queue is as it was.
	s.queueChanged(key)
	return false, cause
}

// passLeadLocked takes own, named the next writer, out of the queue and names the caller after it
// instead (handOverLocked). combineMu must be held.
func (s *Store) passLeadLocked(key string, c *keyCombiner, own *pendingMutation) {
	c.queue = slices.DeleteFunc(c.queue, func(p *pendingMutation) bool { return p == own })
	s.handOverLocked(key, c)
}

// handOverLocked names the first queued caller the next writer, or removes the record's combiner
// when none is queued. combineMu must be held.
func (s *Store) handOverLocked(key string, c *keyCombiner) {
	if len(c.queue) > 0 {
		c.queue[0].done <- combineOutcome{lead: true}
		return
	}
	delete(s.combiners, key)
}

// queueChanged runs queueHook, when a test set one, with key, whose queue a caller may just have
// joined or left. The queue need not have changed (leave), so whoever the hook tells reads the
// queue again rather than taking the call for a change. Its callers do not hold combineMu.
func (s *Store) queueChanged(key string) {
	if s.queueHook != nil {
		s.queueHook(key)
	}
}

// writeBatch writes every mutation queued for the record in one compare-and-swap within ctx, tells
// each queued caller the outcome, and hands the writer's role to the first caller that queued
// since, unless the write let the role go and could not take it back (writerRole). It reports and
// hands over even when the write panics, so no queued caller waits forever. ownChanged is own's
// own answer out of the batch's answers (batch.answer), and nothing when the write failed; each
// queued caller is told its own in the same way.
func (s *Store) writeBatch(ctx context.Context, key string, c *keyCombiner, own *pendingMutation, identity State) (ownChanged bool, err error) {
	b := batch{role: &writerRole{s: s, key: key, c: c, held: true}}
	s.combineMu.Lock()
	b.take(c)
	s.combineMu.Unlock()
	s.queueChanged(key)
	// written is the write's own outcome, which every caller's answer is taken from.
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
	return b.answer(slices.Index(b.pending, own), written)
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

// batch is the mutations one write carries, in arrival order, and each one's own answer.
type batch struct {
	pending []*pendingMutation
	// changed holds one answer per caller of the batch, indexed as pending is. The answer is per
	// caller rather than per batch because a batch carries several callers' mutations: one the
	// record already held, or one the record's own rules refuse as older, changes nothing
	// although the write it rode lands and another caller's mutation in it changed the record.
	// Keeping the answers here rather than on each pendingMutation keeps them to the goroutine
	// writing the batch, which is the only one that may read or write them, so a caller that has
	// left the queue races nobody for its own.
	changed []bool
	// role is the role of writing the record, which the batch's write holds (writeBatch).
	role *writerRole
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

// apply applies the batch's mutations to st in arrival order, a commit status's only when
// statuses is set and a held write's only when stored says the write read a record, and reports
// whether any of them changed st. Each apply answers for every caller afresh, since a retry
// applies the batch to a record it has read again, and a write at a bound applies it again
// without its statuses (write), so what the apply whose record was written left is what each
// caller is told; a status left out changed nothing, and neither does a held write that found no
// record, which is the whole of its rule: the record of a commit the bucket no longer holds is
// never made again (updateHeld).
func (b *batch) apply(st *State, statuses, stored bool) bool {
	changed := false
	for i, pending := range b.pending {
		b.changed[i] = (statuses || pending.status == "") && (stored || !pending.heldOnly) && pending.mutate(st)
		changed = changed || b.changed[i]
	}
	return changed
}

func (b *batch) hasHeldOnlyMutation() bool {
	return slices.ContainsFunc(b.pending, func(pending *pendingMutation) bool { return pending.heldOnly })
}

// statuses returns the contexts of the commit statuses that changed the record at the batch's
// last apply, in arrival order.
func (b *batch) statuses() []string {
	var contexts []string
	for i, pending := range b.pending {
		if pending.status != "" && b.changed[i] {
			contexts = append(contexts, pending.status)
		}
	}
	return contexts
}

// answer is caller i's outcome of a write that answered err: whether its own mutation changed the
// record, which is false whenever err is non-nil, and err. A commit status that rode a write the
// bounds refused for its checks (bus.ErrTooLarge, the record written marked Overflowed) answers no
// change and no error instead: at a bound a status is not recorded, which is no failure (write).
func (b *batch) answer(i int, err error) (bool, error) {
	if err != nil && b.pending[i].status != "" && errors.Is(err, bus.ErrTooLarge) {
		return false, nil
	}
	return err == nil && b.changed[i], err
}
