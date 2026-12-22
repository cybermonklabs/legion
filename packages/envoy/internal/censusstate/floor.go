package censusstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

// floorReadAttempts bounds the times ReadFloor reads the checkpoint again when its head is
// deleted under a read of its chunks.
const floorReadAttempts = 3

// FloorRead is what a read of the floor checkpoint from the bucket's leader found, as FrontierRead
// is for the census record: the epoch of the incarnation it read, the revision a write over what it
// found is fenced on, and the checkpoint, nil where the key holds none. A read whose error is
// ErrMalformed or ErrUnsupportedVersion carries the revision of the value it could not read, and
// no checkpoint.
type FloorRead struct {
	Epoch    uint64
	Revision uint64
	Record   *Floor
	// layout is the layout of Record as the bucket stores it, the zero layout for a checkpoint
	// stored whole and for every read that found no checkpoint it could read: only the chunks of
	// a checkpoint bound to its key are ever proved to be its own, so only they are deleted once a
	// commit replaces it.
	layout kvchunk.Layout
	// unsupported marks a read of a later format's checkpoint, over which no commit writes.
	unsupported bool
}

// FloorProposal is a commit of the floor checkpoint: the stream it counts, the owner token of the
// census holder that writes it, and the floor counting's state, one JSON value the counting
// encodes and decodes itself.
type FloorProposal struct {
	Stream string
	Owner  string
	State  json.RawMessage
}

// FloorCommit is what a commit of the floor checkpoint came to, as FrontierCommit says for the
// census record: Committed at Revision as Record, or not, with Current the leader's read after it,
// whose Owner tells a holder whether another took the checkpoint; or an error wrapping
// ErrUnresolved, with Record the candidate to resolve (ResolveFloor). A commit that landed answers
// in Current the read of the checkpoint it wrote, its layout included, which the holder's next
// commit is fenced on, so that commit deletes the chunks of this one once it replaces it.
type FloorCommit struct {
	Committed bool
	Revision  uint64
	Record    Floor
	Current   FloorRead
}

// ReadFloor reads the floor checkpoint from the bucket's leader within ctx: the head
// (bus.KeyValue.ReadFromLeader), then, for a manifest, its chunks from the leader (kvchunk.Read),
// at the revision kvchunk.Read answers, which is a newer head's where a rewrite replaced the one
// read first. A checkpoint whose chunks do not join, or that is no checkpoint of this format and
// key, is ErrMalformed with no layout, and one of a later format ErrUnsupportedVersion; neither is
// read as no checkpoint. A read that finds the bucket gone opens it again, creating it, and reads
// the new bucket.
func (s *Store) ReadFloor(ctx context.Context) (FloorRead, error) {
	if s == nil {
		return FloorRead{}, ErrNotOpen
	}
	read, err := s.readFloor(ctx)
	if gone := s.foundGone(ctx, read.Epoch, err); gone != nil {
		if reopened := s.reopenBucket(ctx, read.Epoch); reopened != nil {
			return FloorRead{}, reopened
		}
		return s.readFloor(ctx)
	}
	return read, err
}

// readFloor is one read of the floor checkpoint through the store's current handle, read again
// when its head was deleted under the read of its chunks.
func (s *Store) readFloor(ctx context.Context) (FloorRead, error) {
	_, kv, epoch, err := s.handle()
	if err != nil {
		return FloorRead{}, err
	}
	for range floorReadAttempts {
		newest, err := kv.ReadFromLeader(ctx, FloorKey)
		if err != nil {
			return FloorRead{Epoch: epoch}, err
		}
		if newest.Kind != bus.LeaderPut {
			return FloorRead{Epoch: epoch, Revision: newest.Revision}, nil
		}
		record, layout, revision, err := kvchunk.Read(ctx, kv, FloorKey, newest.Value, newest.Revision)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			continue
		case errors.Is(err, kvchunk.ErrDamaged):
			return FloorRead{Epoch: epoch, Revision: revision}, fmt.Errorf("%s: %w: %w", FloorKey, ErrMalformed, err)
		case err != nil:
			return FloorRead{Epoch: epoch}, err
		}
		floor, err := decodeFloor(record)
		if err != nil {
			return FloorRead{Epoch: epoch, Revision: revision, unsupported: errors.Is(err, ErrUnsupportedVersion)}, err
		}
		return FloorRead{Epoch: epoch, Revision: revision, Record: &floor, layout: layout}, nil
	}
	return FloorRead{Epoch: epoch}, fmt.Errorf("read %s: its head was deleted under each of %d reads", FloorKey, floorReadAttempts)
}

// CommitFloor writes next as the floor checkpoint at at's revision, with a nonce of its own:
// kvchunk.Write, whose chunks land first and whose head is a compare-and-set sent under ctx
// (bus.KeyValue.UpdateWithin) at that revision, revision 0 included, never a Create. Once the
// head has landed it deletes the chunks of the checkpoint at read, which only a read that decoded
// it names (FloorRead.layout). A refused head (kvchunk.Written.Stored false) answers the leader's
// read; any other failure is read back by the commit's nonce (ResolveFloor), since a head sent may
// land. It never writes again over a newer revision itself: a holder that finds another owner in
// Current stops. A read of another bucket incarnation is refused unsent, as is a read of a later
// format's checkpoint (ErrUnsupportedVersion) and a proposal this format cannot hold (ErrInvalid).
func (s *Store) CommitFloor(ctx context.Context, at FloorRead, next FloorProposal) (FloorCommit, error) {
	if s == nil {
		return FloorCommit{}, ErrNotOpen
	}
	if at.unsupported {
		return FloorCommit{}, fmt.Errorf("commit over %s: %w", FloorKey, ErrUnsupportedVersion)
	}
	w, kv, epoch, err := s.handle()
	if err != nil {
		return FloorCommit{}, err
	}
	candidate := Floor{Stream: next.Stream, Owner: next.Owner, Nonce: newNonce(), State: slices.Clone(next.State)}
	if err := candidate.check(); err != nil {
		return FloorCommit{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if epoch != at.Epoch {
		return s.floorRefused(ctx, candidate)
	}
	record, err := encodeFloor(candidate)
	if err != nil {
		return FloorCommit{}, err
	}
	written, err := kvchunk.Write(ctx, kv, FloorKey, record, nil, at.layout, func(ctx context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
		return kv.UpdateWithin(ctx, FloorKey, head, at.Revision)
	}, s.now, s.logger(), floorRecordName, nil)
	switch {
	case err == nil && written.Stored:
		s.put(w, epoch, FloorKey, row{epoch: epoch, revision: written.Revision, floor: &candidate, layout: written.Layout})
		landed := FloorRead{Epoch: epoch, Revision: written.Revision, Record: &candidate, layout: written.Layout}
		return FloorCommit{Committed: true, Revision: written.Revision, Record: candidate, Current: landed}, nil
	case err == nil:
		return s.floorRefused(ctx, candidate)
	}
	return s.ResolveFloor(ctx, candidate)
}

// floorRefused is a commit of candidate that did not land, with the leader's read now, as
// frontierRefused is for the census record.
func (s *Store) floorRefused(ctx context.Context, candidate Floor) (FloorCommit, error) {
	current, err := s.ReadFloor(ctx)
	return FloorCommit{Record: candidate, Current: current}, err
}

// ResolveFloor decides whether candidate, a commit of the checkpoint that failed or whose answer
// was lost, landed, by its nonce, as ResolveFrontier does for the census record: the leader's
// checkpoint carrying it is the commit, taken into the copy. A read that finds the bucket gone
// opens it again (ReadFloor), and the commit had not landed in the new bucket.
func (s *Store) ResolveFloor(ctx context.Context, candidate Floor) (FloorCommit, error) {
	if s == nil {
		return FloorCommit{}, ErrNotOpen
	}
	current, err := s.ReadFloor(ctx)
	switch {
	case errors.Is(err, ErrMalformed) || errors.Is(err, ErrUnsupportedVersion):
		return FloorCommit{Record: candidate, Current: current}, err
	case err != nil:
		return FloorCommit{Record: candidate}, fmt.Errorf("%w: read %s back: %w", ErrUnresolved, FloorKey, err)
	case current.Record != nil && current.Record.Nonce == candidate.Nonce:
		landed := *current.Record
		if w := s.watch(); w != nil {
			s.put(w, current.Epoch, FloorKey, row{epoch: current.Epoch, revision: current.Revision, floor: &landed, layout: current.layout})
		}
		return FloorCommit{Committed: true, Revision: current.Revision, Record: landed, Current: current}, nil
	}
	return FloorCommit{Record: candidate, Current: current}, nil
}
