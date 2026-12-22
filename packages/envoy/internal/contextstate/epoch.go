package contextstate

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// HeadSourceConsumerPrefix begins the name of each epoch's durable consumer of the bucket's
	// stream, through which ENVOY_NOTIFICATIONS sources the head keys: envoy_context_heads_<epoch>.
	HeadSourceConsumerPrefix = "envoy_context_heads_"
	// recordsStream is the stream of envoy_context_records.
	recordsStream = "KV_" + native.ContextRecordsBucket
)

// HeadSource is one stream a stream sources, by name, and the durable consumer it sources through,
// "" for a source that names none.
type HeadSource struct {
	Stream, Consumer string
}

// HeadEpochs are the epochs of the bucket's source whose records count, from First, the epoch the
// bucket's restore began or 1 with no restore, through Last, the epoch whose consumer
// ENVOY_NOTIFICATIONS's source names now, or First where no source names a consumer. A restore of
// either stream attaches the next epoch's consumer, and only a restore of the bucket records that
// epoch in the bucket's recovery record.
type HeadEpochs struct {
	First, Last uint64
	// Restore is the bucket's restore, which Restored reports it has.
	Restore  listenerwire.RecoveryLink
	Restored bool
	// Sourced is the epoch ENVOY_NOTIFICATIONS's source names, which Named reports it names.
	Sourced uint64
	Named   bool
}

// HeadEpochOf is the HeadEpochs of bucket, the chain of envoy_context_records' recovery records
// (listenerwire.DecodeRecoveryChain), and sources, ENVOY_NOTIFICATIONS's sources. A source of the
// bucket through a consumer that names no epoch, and a sourced epoch below the bucket's restore
// epoch, are refused.
func HeadEpochOf(bucket listenerwire.RecoveryChain, sources []HeadSource) (HeadEpochs, error) {
	epochs := HeadEpochs{First: 1}
	if restore, ok := bucket.Restore(); ok {
		epochs.First, epochs.Restore, epochs.Restored = restore.Epoch, restore, true
	}
	sourced, named, err := SourceEpoch(sources)
	if err != nil {
		return HeadEpochs{}, err
	}
	epochs.Last, epochs.Sourced, epochs.Named = epochs.First, sourced, named
	if named {
		if sourced < epochs.First {
			return HeadEpochs{}, fmt.Errorf("ENVOY_NOTIFICATIONS sources %s through epoch %d, below the bucket's restore epoch %d", recordsStream, sourced, epochs.First)
		}
		epochs.Last = sourced
	}
	return epochs, nil
}

// SourceEpoch is the newest epoch whose consumer ENVOY_NOTIFICATIONS sources the bucket's stream
// through, of sources, ENVOY_NOTIFICATIONS's sources. named is false when no source of the bucket
// names a consumer. The bucket's recovery record bounds an epoch at native.JSONSequenceMax, so a
// consumer naming no epoch from 1 to that bound is refused.
func SourceEpoch(sources []HeadSource) (uint64, bool, error) {
	var newest uint64
	named := false
	for _, source := range sources {
		if source.Stream != recordsStream || source.Consumer == "" {
			continue
		}
		raw, ok := strings.CutPrefix(source.Consumer, HeadSourceConsumerPrefix)
		epoch, err := strconv.ParseUint(raw, 10, 64)
		if !ok || err != nil || epoch == 0 || epoch > native.JSONSequenceMax {
			return 0, false, fmt.Errorf("ENVOY_NOTIFICATIONS sources %s through the consumer %q, which names no epoch from 1 to %d", recordsStream, source.Consumer, uint64(native.JSONSequenceMax))
		}
		newest, named = max(newest, epoch), true
	}
	return newest, named, nil
}
