package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// headEpoch is what a landing reads of the bucket's source: the hash of each epoch's consumer from
// the epoch the bucket's restore began, or the first with no restore, through the epoch whose
// consumer ENVOY_NOTIFICATIONS's source names now. A restore of ENVOY_NOTIFICATIONS after the
// bucket's begins a later epoch, and the records each epoch between stored hold revisions written
// after the bucket's restore, so every one of them counts.
type headEpoch struct {
	hashes          []string
	restored        bool
	restoredThrough uint64
	source          uint64
	sourceNamed     bool
	bucketHistory   []listenerwire.RecoveryLink
	streamHistory   []listenerwire.RecoveryLink
	// origin is the bucket stream's identity read with the epoch, the bucket's logical generation,
	// which a commit written on this read names as its identity's origin.
	origin string
	// notifications is ENVOY_NOTIFICATIONS's identity read with the epoch, which a restore of that
	// stream changes.
	notifications string
	// apiPrefix is the external API prefix of ENVOY_NOTIFICATIONS's source of the bucket read with
	// the epoch (sourcePrefix), under which a record's header is read.
	apiPrefix string
}

// maxHeadEpochs is the most epochs a landing hashes, from the epoch the bucket's restore began, or
// the first, through the epoch ENVOY_NOTIFICATIONS's source names. The spec sets no bound, and this
// one cannot refuse a real deployment: each epoch is one rebuild of the bucket's source consumer,
// by a restore of either stream, and the window a head's records are read in holds far fewer. 1024
// epochs is one rebuild a day for 2.8 years with no restore of the bucket, and costs a landing
// 1024 SHA-256 sums and 8 KiB of hashes. A source past it names a consumer no history made: the
// read fails naming that consumer, and the request answers unavailable, never a wrong landing.
const maxHeadEpochs = 1024

// errEpochChanged is a landing read under an epoch that both streams' recovery state, read again
// after the record read, no longer gives: a restore came between, or one of the two reads was a
// stale copy's, so the record decided under a history the streams may not hold.
var errEpochChanged = errors.New("the bucket's source epochs changed across a landing's record read")

func (s *Service) currentHeadEpoch(ctx context.Context, conn *bus.Client) (headEpoch, error) {
	status, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery state: %w", contextRecordsStream, err)
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return headEpoch{}, fmt.Errorf("read the source of %s: %w", bus.Stream, err)
	}
	return headEpochOf(status, notifications)
}

// unchangedEpoch answers decided, a landing read under e, once both streams' recovery state, read
// again after the record read, gives e again: a record of no epoch counts as landed only under a
// chain read both before and after it. A change answers errEpochChanged; a failed read answers its
// error as landingEnded words it for the landing wait that wait bounds.
func (s *Service) unchangedEpoch(ctx, wait context.Context, conn *bus.Client, e headEpoch, decided landing) (landing, error) {
	again, err := s.currentHeadEpoch(wait, conn)
	if err != nil {
		return landing{}, s.landingEnded(ctx, wait, err)
	}
	if !e.same(again) {
		return landing{}, fmt.Errorf("%w: the bucket %s and %s %s, then the bucket %s and %s %s", errEpochChanged, e.origin, bus.Stream, e.notifications, again.origin, bus.Stream, again.notifications)
	}
	return decided, nil
}

// same reports whether e and o count the same records: the same epochs, the same restore of the
// bucket, and both streams' same identities and source prefix.
func (e headEpoch) same(o headEpoch) bool {
	return slices.Equal(e.hashes, o.hashes) && e.restored == o.restored && e.restoredThrough == o.restoredThrough &&
		e.origin == o.origin && e.notifications == o.notifications && e.apiPrefix == o.apiPrefix &&
		e.source == o.source && e.sourceNamed == o.sourceNamed &&
		slices.Equal(e.bucketHistory, o.bucketHistory) && slices.Equal(e.streamHistory, o.streamHistory)
}

func headEpochOf(status, notifications bus.StreamStatus) (headEpoch, error) {
	chain, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, status.ID, status.Metadata)
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery records: %w", contextRecordsStream, err)
	}
	history, err := listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery records: %w", bus.Stream, err)
	}
	epochs, err := contextstate.HeadEpochOf(chain, headSources(notifications.Sources))
	if err != nil {
		return headEpoch{}, err
	}
	if epochs.Named && epochs.Sourced-epochs.First >= maxHeadEpochs {
		return headEpoch{}, fmt.Errorf("%s sources %s through the consumer %q, %d epochs from epoch %d, where a landing counts from, more than the %d a landing hashes",
			bus.Stream, contextRecordsStream, contextstate.HeadSourceConsumerPrefix+strconv.FormatUint(epochs.Sourced, 10), epochs.Sourced-epochs.First+1, epochs.First, maxHeadEpochs)
	}
	current := headEpoch{
		origin: status.ID, notifications: notifications.ID, apiPrefix: sourcePrefix(notifications.Sources),
		restored: epochs.Restored, restoredThrough: epochs.Restore.RestoredThrough,
		source: epochs.Sourced, sourceNamed: epochs.Named,
		bucketHistory: chain.Links(), streamHistory: history.Links(),
	}
	current.hashes = make([]string, 0, epochs.Last-epochs.First+1)
	for epoch := epochs.First; epoch <= epochs.Last; epoch++ {
		current.hashes = append(current.hashes, contextstate.SourceHash(contextstate.HeadSourceConsumerPrefix+strconv.FormatUint(epoch, 10)))
	}
	return current, nil
}

// headSources are ENVOY_NOTIFICATIONS's sources as the epoch rule takes them
// (contextstate.HeadEpochOf, contextstate.SourceEpoch).
func headSources(sources []bus.StreamSource) []contextstate.HeadSource {
	out := make([]contextstate.HeadSource, 0, len(sources))
	for _, source := range sources {
		out = append(out, contextstate.HeadSource{Stream: source.Name, Consumer: source.Consumer})
	}
	return out
}

// current reports whether r came through the consumer of an epoch e counts: a record of an epoch
// before the bucket's restore is one from before it, at a revision the restore may have reused. A
// record of a source that names no consumer counts only while the bucket has no restore.
func (e headEpoch) current(r headRecord) bool {
	return slices.Contains(e.hashes, r.epoch) || (!e.restored && r.epoch == "")
}

// landingAnchor identifies a sourced record that proves progress in one notification history.
// Its sequence is not a bound on any particular head subject.
type landingAnchor struct {
	identity string
	seq      uint64
}

// lastSourced returns the newest sourced revision and its destination record as a progress anchor.
func (e headEpoch) lastSourced(ctx context.Context, conn *bus.Client) (revision uint64, anchor landingAnchor, err error) {
	newest, err := conn.LastBySubject(ctx, bus.Stream, native.ContextPrefix+">")
	if errors.Is(err, bus.ErrNoMessage) {
		return 0, landingAnchor{}, nil
	}
	if err != nil {
		return 0, landingAnchor{}, fmt.Errorf("read the newest record of %s>: %w", native.ContextPrefix, err)
	}
	revision, hash, ok := sourceOrigin(newest.Header, e.apiPrefix)
	if !ok || !e.current(headRecord{epoch: hash}) {
		return 0, landingAnchor{}, nil
	}
	return revision, landingAnchor{identity: e.notifications, seq: newest.Sequence}, nil
}

// restoredValue reports whether h's value has landed by the bucket's restore: a value at or below
// restored_through has, also when a record from before the restore names a higher revision. A value
// above it, a restore's loss mark among them, lands only by a current-epoch record: the restore
// reuses revisions, so an earlier epoch's record of a higher revision proves nothing about it.
func (e headEpoch) restoredValue(h head) bool {
	return e.restored && h.revision <= e.restoredThrough
}
