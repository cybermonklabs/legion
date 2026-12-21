package contextstate_test

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
)

// restoredBucket is the recovery chain of the bucket's stream after a restore that began epoch, or,
// at epoch 0, of a bucket no restore made.
func restoredBucket(t *testing.T, epoch uint64) listenerwire.RecoveryChain {
	t.Helper()
	const stream, identity = "KV_envoy_context_records", "bucket-after-the-restore"
	metadata := map[string]string{}
	if epoch > 0 {
		record, err := listenerwire.EncodeCatchup(listenerwire.CatchupBucketRecoveryRecord{
			RecoveryID: "test-written-bucket-recovery", PreviousStreamID: "bucket-before-the-restore", StreamID: identity,
			RestoredThrough: 40, Epoch: epoch, SyncCompleted: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
	}
	chain, err := listenerwire.DecodeRecoveryChain(stream, identity, metadata)
	if err != nil {
		t.Fatal(err)
	}
	return chain
}

// sourcing is ENVOY_NOTIFICATIONS's sources of the bucket's stream, through the consumer of each of
// epochs, as storage names each epoch's consumer.
func sourcing(epochs ...uint64) []contextstate.HeadSource {
	var sources []contextstate.HeadSource
	for _, epoch := range epochs {
		sources = append(sources, contextstate.HeadSource{Stream: "KV_envoy_context_records", Consumer: contextstate.HeadSourceConsumerPrefix + strconv.FormatUint(epoch, 10)})
	}
	return sources
}

// The epochs of the bucket's source run from the one the bucket's restore began, or the first with
// no restore, through the epoch whose consumer ENVOY_NOTIFICATIONS's source names now; a source of
// another stream counts for nothing, and a sourced epoch below the bucket's restore, or a consumer
// that names no epoch, is refused.
func TestHeadEpochOfRunsFromTheBucketRestoreToTheSourcesConsumer(t *testing.T) {
	for _, row := range []struct {
		name                 string
		restore              uint64
		sources              []contextstate.HeadSource
		first, last, sourced uint64
	}{
		{name: "no restore, the first epoch's source", sources: sourcing(1), first: 1, last: 1, sourced: 1},
		{name: "no restore, ENVOY_NOTIFICATIONS restored twice", sources: sourcing(3), first: 1, last: 3, sourced: 3},
		{name: "a bucket restore began epoch 2, sourced through it", restore: 2, sources: sourcing(2), first: 2, last: 2, sourced: 2},
		{name: "a bucket restore began epoch 2, ENVOY_NOTIFICATIONS restored twice since", restore: 2, sources: sourcing(4), first: 2, last: 4, sourced: 4},
		{name: "a bucket restore began epoch 2, the earlier consumer attached again beside it", restore: 2, sources: sourcing(2, 1), first: 2, last: 2, sourced: 2},
		{name: "a bucket restore began epoch 3, no consumer named yet", restore: 3, first: 3, last: 3},
		{name: "a source of another stream", sources: []contextstate.HeadSource{{Stream: "KV_other", Consumer: "other_7"}}, first: 1, last: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			epochs, err := contextstate.HeadEpochOf(restoredBucket(t, row.restore), row.sources)
			if err != nil {
				t.Fatal(err)
			}
			if epochs.First != row.first || epochs.Last != row.last || epochs.Restored != (row.restore > 0) ||
				epochs.Sourced != row.sourced || epochs.Named != (row.sourced > 0) {
				t.Fatalf("the epochs are %+v, want %d through %d, restored %v, sourced %d", epochs, row.first, row.last, row.restore > 0, row.sourced)
			}
		})
	}
	for _, row := range []struct {
		name    string
		restore uint64
		sources []contextstate.HeadSource
	}{
		{name: "a source below the bucket's restore", restore: 3, sources: sourcing(2)},
		{name: "a consumer that names no epoch", sources: []contextstate.HeadSource{{Stream: "KV_envoy_context_records", Consumer: "envoy_context_heads_x"}}},
		{name: "a consumer of epoch 0", sources: sourcing(0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if epochs, err := contextstate.HeadEpochOf(restoredBucket(t, row.restore), row.sources); err == nil {
				t.Fatalf("the epochs were read as %+v, want an error", epochs)
			}
		})
	}
}
