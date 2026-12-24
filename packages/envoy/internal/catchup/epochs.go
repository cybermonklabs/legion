package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
	// Dating and the epoch must share one notifications read: a restore between separate reads
	// could otherwise apply the earlier stream's sequence floor to the later recovery history.
	notificationsFirst, notificationsLast, notificationsRestoredThrough uint64
	notificationsHistory                                                listenerwire.RecoveryChain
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
	first := uint64(1)
	current := headEpoch{origin: status.ID, notifications: notifications.ID, apiPrefix: sourcePrefix(notifications.Sources)}
	current.bucketHistory, current.streamHistory = chain.Links(), history.Links()
	current.notificationsHistory = history
	current.notificationsFirst, current.notificationsLast = notifications.FirstSequence, notifications.LastSequence
	if restore, ok := history.Restore(); ok {
		current.notificationsRestoredThrough = restore.RestoredThrough
	}
	if restore, ok := chain.Restore(); ok {
		first = restore.Epoch
		current.restored = true
		current.restoredThrough = restore.RestoredThrough
	}
	sourced, named, err := sourceEpoch(notifications.Sources)
	if err != nil {
		return headEpoch{}, err
	}
	current.source, current.sourceNamed = sourced, named
	last := first
	if named {
		switch {
		case sourced < first:
			return headEpoch{}, fmt.Errorf("%s sources %s through epoch %d, below the bucket's restore epoch %d", bus.Stream, contextRecordsStream, sourced, first)
		case sourced-first >= maxHeadEpochs:
			return headEpoch{}, fmt.Errorf("%s sources %s through the consumer %q, %d epochs from epoch %d, where a landing counts from, more than the %d a landing hashes",
				bus.Stream, contextRecordsStream, headSourceConsumerPrefix+strconv.FormatUint(sourced, 10), sourced-first+1, first, maxHeadEpochs)
		}
		last = sourced
	}
	current.hashes = make([]string, 0, last-first+1)
	for epoch := first; epoch <= last; epoch++ {
		current.hashes = append(current.hashes, contextstate.SourceHash(headSourceConsumerPrefix+strconv.FormatUint(epoch, 10)))
	}
	return current, nil
}

// sourceEpoch is the newest epoch whose consumer ENVOY_NOTIFICATIONS sources the bucket's stream
// through. A restore of either stream attaches the next epoch's consumer, and only a restore of
// the bucket records that epoch in the bucket's recovery record, which bounds it at
// native.JSONSequenceMax; a consumer naming no epoch from 1 to that bound is refused. named is
// false when no source of the bucket names a consumer.
func sourceEpoch(sources []bus.StreamSource) (uint64, bool, error) {
	var newest uint64
	named := false
	for _, source := range sources {
		if source.Name != contextRecordsStream || source.Consumer == "" {
			continue
		}
		raw, ok := strings.CutPrefix(source.Consumer, headSourceConsumerPrefix)
		epoch, err := strconv.ParseUint(raw, 10, 64)
		if !ok || err != nil || epoch == 0 || epoch > native.JSONSequenceMax {
			return 0, false, fmt.Errorf("%s sources %s through the consumer %q, which names no epoch from 1 to %d", bus.Stream, contextRecordsStream, source.Consumer, uint64(native.JSONSequenceMax))
		}
		newest, named = max(newest, epoch), true
	}
	return newest, named, nil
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
