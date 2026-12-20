package catchup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const sourceHashDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// headEpoch is what a landing reads of the bucket's source: the hash of each epoch's consumer from
// the epoch the bucket's restore began, or the first with no restore, through the epoch whose
// consumer ENVOY_NOTIFICATIONS's source names now. A restore of ENVOY_NOTIFICATIONS after the
// bucket's begins a later epoch, and the records each epoch between stored hold revisions written
// after the bucket's restore, so every one of them counts.
type headEpoch struct {
	hashes          []string
	restored        bool
	restoredThrough uint64
	// origin is the bucket stream's identity read with the epoch, the bucket's logical generation,
	// which a commit written on this read names as its identity's origin.
	origin string
}

// sourceConsumerHash reproduces nats-server's source index hash so records can be tied to the
// epoch consumer named in their Nats-Stream-Source header.
func sourceConsumerHash(name string) string {
	sum := sha256.Sum256([]byte(name))
	hash := make([]byte, sourceHashBytes)
	for i := range hash {
		hash[i] = sourceHashDigits[int(sum[i])%len(sourceHashDigits)]
	}
	return string(hash)
}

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

func headEpochOf(status, notifications bus.StreamStatus) (headEpoch, error) {
	chain, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, status.ID, status.Metadata)
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery records: %w", contextRecordsStream, err)
	}
	first := uint64(1)
	current := headEpoch{origin: status.ID}
	if restore, ok := chain.Restore(); ok {
		first = restore.Epoch
		current.restored = true
		current.restoredThrough = restore.RestoredThrough
	}
	sourced, named, err := sourceEpoch(notifications.Sources)
	if err != nil {
		return headEpoch{}, err
	}
	last := first
	if named {
		if sourced < first {
			return headEpoch{}, fmt.Errorf("%s sources %s through epoch %d, below the bucket's restore epoch %d", bus.Stream, contextRecordsStream, sourced, first)
		}
		last = sourced
	}
	current.hashes = make([]string, 0, last-first+1)
	for epoch := first; epoch <= last; epoch++ {
		current.hashes = append(current.hashes, sourceConsumerHash(headSourceConsumerPrefix+strconv.FormatUint(epoch, 10)))
	}
	return current, nil
}

// sourceEpoch is the newest epoch whose consumer ENVOY_NOTIFICATIONS sources the bucket's stream
// through. A restore of either stream attaches the next epoch's consumer, and only a restore of
// the bucket records that epoch in the bucket's recovery record. named is false when no source of
// the bucket names a consumer.
func sourceEpoch(sources []bus.StreamSource) (uint64, bool, error) {
	var newest uint64
	named := false
	for _, source := range sources {
		if source.Name != contextRecordsStream || source.Consumer == "" {
			continue
		}
		raw, ok := strings.CutPrefix(source.Consumer, headSourceConsumerPrefix)
		epoch, err := strconv.ParseUint(raw, 10, 64)
		if !ok || err != nil || epoch == 0 {
			return 0, false, fmt.Errorf("%s sources %s through the consumer %q, which names no epoch", bus.Stream, contextRecordsStream, source.Consumer)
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

// lastSourced is the last sourced revision under e: the revision the newest record of the head and
// sync subjects names, read at the leader of ENVOY_NOTIFICATIONS, held false where that record came
// through no epoch e counts or the subjects hold none. The source stores the bucket's head and sync
// records in the bucket's order, so every value at or below that revision has landed.
func (e headEpoch) lastSourced(ctx context.Context, conn *bus.Client) (revision uint64, held bool, err error) {
	newest, err := conn.LastBySubject(ctx, bus.Stream, native.ContextPrefix+">")
	if errors.Is(err, bus.ErrNoMessage) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the newest record of %s>: %w", native.ContextPrefix, err)
	}
	revision, hash, ok := sourceOrigin(newest.Header)
	if !ok || !e.current(headRecord{epoch: hash}) {
		return 0, false, nil
	}
	return revision, true, nil
}

func (e headEpoch) restoredValue(h head, record headRecord, held bool) bool {
	if !e.restored {
		return false
	}
	if h.revision <= e.restoredThrough {
		return true
	}
	// Reused revisions cannot prove a new commit or collection landed after the restore.
	return h.value != nil && h.value.Lost != "" && h.value.Collect == nil &&
		held && !record.marker && !e.current(record) &&
		record.revision > e.restoredThrough && record.revision > h.revision
}
