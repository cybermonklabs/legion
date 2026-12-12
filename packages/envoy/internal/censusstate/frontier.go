package censusstate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// FrontierRead is what a read of the census record from the bucket's leader found: the epoch of
// the bucket incarnation it read, the revision a write over what it found is fenced on - the
// record's, a delete or purge marker's, a put the server wrote, or 0 for a key that holds nothing
// at all - and the record, nil where the key holds none. A read whose error is ErrMalformed or
// ErrUnsupportedVersion carries the revision of the value it could not read, and no record.
type FrontierRead struct {
	Epoch    uint64
	Revision uint64
	Record   *Frontier
	// unsupported marks a read of a later format's record, over which no commit writes.
	unsupported bool
}

// FrontierUpdate is an ordinary commit of the census record: the frontier F, the awaited sequences
// and the uncounted total U it moves to. It keeps the stream and the baseline of the record it
// updates, and moves neither F nor U back.
type FrontierUpdate struct {
	Frontier  uint64
	Awaited   []uint64
	Uncounted uint64
}

// Baseline is the record of a new count: the stream it counts, its baseline sequence, and the
// frontier, awaited sequences and uncounted total it starts with. The census decides the
// baseline's boundary; the store records the writer's wall-clock time with it (StartBaseline).
type Baseline struct {
	Stream    string
	Sequence  uint64
	Frontier  uint64
	Awaited   []uint64
	Uncounted uint64
}

// FrontierCommit is what a commit of the census record came to. Committed says the record landed:
// at Revision, as Record, the record with the commit's nonce and its baseline's write time.
// Otherwise the commit was refused, or had not landed by the time of the leader's read that
// followed it, which Current answers; a commit whose answer was lost and whose read did not answer
// is an error wrapping ErrUnresolved instead, with Record the candidate to resolve
// (ResolveFrontier). A write still in flight at Current's read can land after it, at the revision
// it was fenced on and nowhere else, so a later commit at that revision is refused if it does.
type FrontierCommit struct {
	Committed bool
	Revision  uint64
	Record    Frontier
	Current   FrontierRead
}

// ReadFrontier reads the census record from the bucket's leader (bus.KeyValue.ReadFromLeader),
// which holds every write the bucket took, within ctx. A value that is no record of this format is
// an error, never a zero record or no record: ErrUnsupportedVersion for a later format, which no
// commit writes over, and ErrMalformed for anything else, which a commit may replace at the read's
// revision. A read that finds the bucket gone opens it again, creating it (reopen), and reads the
// new bucket, so a census start finds no record there. Any other error is a read that did not
// answer.
func (s *Store) ReadFrontier(ctx context.Context) (FrontierRead, error) {
	if s == nil {
		return FrontierRead{}, ErrNotOpen
	}
	read, err := s.readFrontier(ctx)
	if gone := s.foundGone(ctx, read.Epoch, err); gone != nil {
		if reopened := s.reopenBucket(ctx, read.Epoch); reopened != nil {
			return FrontierRead{}, reopened
		}
		return s.readFrontier(ctx)
	}
	return read, err
}

// readFrontier is one leader read of the census record through the store's current handle.
func (s *Store) readFrontier(ctx context.Context) (FrontierRead, error) {
	_, kv, epoch, err := s.handle()
	if err != nil {
		return FrontierRead{}, err
	}
	newest, err := kv.ReadFromLeader(ctx, FrontierKey)
	if err != nil {
		return FrontierRead{Epoch: epoch}, err
	}
	read := FrontierRead{Epoch: epoch, Revision: newest.Revision}
	if newest.Kind != bus.LeaderPut {
		return read, nil
	}
	record, err := decodeFrontier(newest.Value)
	if err != nil {
		read.unsupported = errors.Is(err, ErrUnsupportedVersion)
		return read, err
	}
	read.Record = &record
	return read, nil
}

// CommitFrontier writes update over at.Record, the record a read found, at at's revision: the
// stream and the baseline at.Record holds, update's frontier, awaited sequences and uncounted
// total, and a nonce of its own. It refuses before sending anything a read that found no record
// (a new count is StartBaseline's), an update that moves F or U back or holds an awaited list this
// format cannot (ErrInvalid), and a read of a later format's record (ErrUnsupportedVersion). See
// FrontierCommit for what it answers.
func (s *Store) CommitFrontier(ctx context.Context, at FrontierRead, update FrontierUpdate) (FrontierCommit, error) {
	if s == nil {
		return FrontierCommit{}, ErrNotOpen
	}
	if at.unsupported {
		return FrontierCommit{}, fmt.Errorf("commit over %s: %w", FrontierKey, ErrUnsupportedVersion)
	}
	if at.Record == nil {
		return FrontierCommit{}, fmt.Errorf("%w: an ordinary commit updates a record, and the read found none", ErrInvalid)
	}
	if update.Frontier < at.Record.Frontier || update.Uncounted < at.Record.Uncounted {
		return FrontierCommit{}, fmt.Errorf("%w: the commit moves the frontier from %d to %d or the uncounted total from %d to %d, back",
			ErrInvalid, at.Record.Frontier, update.Frontier, at.Record.Uncounted, update.Uncounted)
	}
	next := *at.Record
	next.Frontier, next.Awaited, next.Uncounted = update.Frontier, slices.Clone(update.Awaited), update.Uncounted
	return s.commitFrontier(ctx, at, next, false)
}

// StartBaseline writes the record of a new count at at's revision: revision 0 where the read found
// no entry at all, so of two starts one write wins, or the revision of a marker or a record this
// format could not read, which it replaces. The baseline's write time is the writer's UTC wall
// clock, read just before the write is sent: never a test clock, and never read again for this
// candidate, so a lost answer that a read resolves keeps the very time it wrote. It refuses before
// sending anything a read that found a record (an ordinary commit is CommitFrontier's), a baseline
// this format cannot hold (ErrInvalid) and a read of a later format's record.
func (s *Store) StartBaseline(ctx context.Context, at FrontierRead, baseline Baseline) (FrontierCommit, error) {
	if s == nil {
		return FrontierCommit{}, ErrNotOpen
	}
	if at.unsupported {
		return FrontierCommit{}, fmt.Errorf("start a baseline over %s: %w", FrontierKey, ErrUnsupportedVersion)
	}
	if at.Record != nil {
		return FrontierCommit{}, fmt.Errorf("%w: a new baseline replaces no record, and the read found one at revision %d", ErrInvalid, at.Revision)
	}
	next := Frontier{
		Stream: baseline.Stream, BaselineSequence: baseline.Sequence,
		Frontier: baseline.Frontier, Awaited: slices.Clone(baseline.Awaited), Uncounted: baseline.Uncounted,
	}
	return s.commitFrontier(ctx, at, next, true)
}

// commitFrontier writes next, with a fresh nonce and, for a new baseline, the wall clock's time,
// at at's revision through the store's handle: a compare-and-set sent under ctx
// (bus.KeyValue.UpdateWithin), so none of it is sent once the caller has given the write up, never
// a Create, which would write over a marker newer than at. A read of another bucket incarnation is
// refused unsent, since its revision names a place in a stream the bucket no longer holds. A write
// that landed is taken into the copy (put); one the bucket refused, or that found the bucket gone,
// answers the leader's read; one whose answer was lost is read back by its nonce
// (resolveFrontier).
func (s *Store) commitFrontier(ctx context.Context, at FrontierRead, next Frontier, baseline bool) (FrontierCommit, error) {
	w, kv, epoch, err := s.handle()
	if err != nil {
		return FrontierCommit{}, err
	}
	if epoch != at.Epoch {
		return s.frontierRefused(ctx, next)
	}
	next.Nonce = newNonce()
	if baseline {
		next.BaselineWrittenAt = time.Now().UTC()
	}
	if err := next.check(); err != nil {
		return FrontierCommit{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	value, err := encodeFrontier(next)
	if err != nil {
		return FrontierCommit{}, err
	}
	revision, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) { return kv.UpdateWithin(ctx, FrontierKey, value, at.Revision) })
	switch {
	case answered && err == nil:
		s.put(w, epoch, FrontierKey, row{epoch: epoch, revision: revision, frontier: &next})
		return FrontierCommit{Committed: true, Revision: revision, Record: next}, nil
	case answered && bus.IsCASConflict(err):
		return s.frontierRefused(ctx, next)
	case answered && storedNothing(err):
		if gone := s.foundGone(ctx, epoch, err); gone != nil {
			if reopened := s.reopenBucket(ctx, epoch); reopened != nil {
				return FrontierCommit{Record: next}, reopened
			}
			return s.frontierRefused(ctx, next)
		}
		return FrontierCommit{Record: next}, fmt.Errorf("write %s: %w", FrontierKey, err)
	}
	return s.ResolveFrontier(ctx, next)
}

// frontierRefused is a commit of candidate that did not land, with the leader's read of the key
// now: its error, where it has one, is that read's (ErrMalformed, ErrUnsupportedVersion, or one
// that did not answer), and never ErrUnresolved, since nothing of candidate can still land.
func (s *Store) frontierRefused(ctx context.Context, candidate Frontier) (FrontierCommit, error) {
	current, err := s.ReadFrontier(ctx)
	return FrontierCommit{Record: candidate, Current: current}, err
}

// ResolveFrontier decides whether candidate, a commit whose answer was lost, landed, by its nonce:
// the leader's record carrying it is the commit, committed at that record's revision, with the
// very record it wrote - its baseline's write time among it - taken into the copy. Any other
// reading is a commit that had not landed by that read (FrontierCommit.Current). A read that does
// not answer leaves it unresolved (ErrUnresolved), for a later call.
func (s *Store) ResolveFrontier(ctx context.Context, candidate Frontier) (FrontierCommit, error) {
	if s == nil {
		return FrontierCommit{}, ErrNotOpen
	}
	current, err := s.ReadFrontier(ctx)
	switch {
	case errors.Is(err, ErrMalformed) || errors.Is(err, ErrUnsupportedVersion):
		return FrontierCommit{Record: candidate, Current: current}, err
	case err != nil:
		return FrontierCommit{Record: candidate}, fmt.Errorf("%w: read %s back: %w", ErrUnresolved, FrontierKey, err)
	case current.Record != nil && current.Record.Nonce == candidate.Nonce:
		landed := *current.Record
		if w := s.watch(); w != nil {
			s.put(w, current.Epoch, FrontierKey, row{epoch: current.Epoch, revision: current.Revision, frontier: &landed})
		}
		return FrontierCommit{Committed: true, Revision: current.Revision, Record: landed}, nil
	}
	return FrontierCommit{Record: candidate, Current: current}, nil
}

// storedNothing reports whether err, the answered error of a write sent through the bucket's
// jetstream handle (bus.KeyValue.UpdateWithin), says the write stored nothing: a refusal the server
// answered (a *nats.APIError, as the bus names the jetstream package's), one the bus made before
// sending (bus.ErrRefused), or no stream there to take it (jetstream.ErrNoStreamResponse, the
// jetstream package's name for a publish the server answered "no responders"), which a write to a
// deleted bucket answers. Any other error may follow a write that landed.
func storedNothing(err error) bool {
	var refused *nats.APIError
	return errors.As(err, &refused) || errors.Is(err, bus.ErrRefused) || errors.Is(err, jetstream.ErrNoStreamResponse)
}

// foundGone reports, as a non-nil error, that err, a read's or a write's error through a handle of
// epoch, came from a bucket that is gone: the stream-not-found answer itself (bus.BucketMissing),
// or any other failure after which a read of the bucket's stream finds it gone. nil is a bucket
// still there, a read of its stream that did not answer, or no failure at all.
func (s *Store) foundGone(ctx context.Context, epoch uint64, err error) error {
	if err == nil || errors.Is(err, ErrNotOpen) || errors.Is(err, ErrMalformed) || errors.Is(err, ErrUnsupportedVersion) {
		return nil
	}
	if bus.BucketMissing(err) {
		return err
	}
	w, kv, current, handleErr := s.handle()
	if handleErr != nil || current != epoch || w == nil {
		return nil
	}
	if _, probe := kv.ReadStreamState(ctx); bus.BucketMissing(probe) {
		return probe
	}
	return nil
}

// reopenBucket opens the bucket again after a read or a write through a handle of epoch found it
// gone, within ctx: from then on nothing of that incarnation is served (Snapshot), and the attempt
// creates the bucket where it is still gone and moves the watcher onto it (attemptRepair), whose
// read of the new bucket starts a new epoch. A watcher already past epoch was moved by an attempt
// before this one, and nothing more is done. A reopen that failed is retried in the background
// (armRepair), and its error is returned.
func (s *Store) reopenBucket(ctx context.Context, epoch uint64) error {
	for {
		valid := s.validFrom.Load()
		if valid > epoch || s.validFrom.CompareAndSwap(valid, epoch+1) {
			break
		}
	}
	if _, _, current, err := s.handle(); err == nil && current > epoch {
		return nil
	}
	s.openMu.Lock()
	s.reopen = true
	s.openMu.Unlock()
	if _, err := s.repairOnce(ctx); err != nil {
		s.armRepairWithin(ctx)
		return fmt.Errorf("open the census bucket again after it was found gone: %w", err)
	}
	return nil
}
