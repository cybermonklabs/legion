//go:build natslive

package catchup

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// bucketAfterRestore is the status of the bucket's stream after a restore that began epoch, with its
// recovery record in the stream's metadata, or, at epoch 0, of a bucket no restore made.
func bucketAfterRestore(t *testing.T, epoch uint64) bus.StreamStatus {
	t.Helper()
	if epoch == 0 {
		return bus.StreamStatus{ID: "bucket-never-restored"}
	}
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: "test-written-bucket-recovery", PreviousStreamID: "bucket-before-the-restore", StreamID: "bucket-after-the-restore",
		RestoredThrough: 40, Epoch: epoch, SyncCompleted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return bus.StreamStatus{ID: "bucket-after-the-restore", Metadata: map[string]string{listenerwire.CatchupRecoveryMetadataPrefix + "bucket-after-the-restore": string(record)}}
}

// sourcing is the status of ENVOY_NOTIFICATIONS sourcing the bucket's stream through the consumer of
// each of epochs, as storage names each epoch's consumer.
func sourcing(epochs ...uint64) bus.StreamStatus {
	status := bus.StreamStatus{ID: "notifications"}
	for _, epoch := range epochs {
		status.Sources = append(status.Sources, bus.StreamSource{Name: "KV_envoy_context_records", Consumer: "envoy_context_heads_" + strconv.FormatUint(epoch, 10)})
	}
	return status
}

// throughEpoch is a head record the bucket's source stored through epoch's consumer.
func throughEpoch(epoch uint64) headRecord {
	return headRecord{seq: 90, revision: 50, epoch: contextstate.SourceHash("envoy_context_heads_" + strconv.FormatUint(epoch, 10))}
}

// A landing counts a record of each epoch from the one the bucket's restore began, or the first with
// no restore, through the epoch whose consumer ENVOY_NOTIFICATIONS's source names now: a restore of
// ENVOY_NOTIFICATIONS after the bucket's begins a later epoch, and the records the epochs between
// stored land values written after the bucket's restore. A record of an epoch before the bucket's
// restore, or of one no source names yet, is none of them, and a record that names no consumer is
// the first source's only while the bucket has no restore. A source epoch past the native JSON
// integer, and one more than maxHeadEpochs epochs from the bucket's restore, are refused naming
// the consumer, before any epoch is hashed.
func TestALandingCountsEachEpochFromTheBucketRestoreToTheSourcesConsumer(t *testing.T) {
	for _, row := range []struct {
		name            string
		restore         uint64
		sources         []uint64
		counted, passed []uint64
		noConsumer      bool
	}{
		{name: "no restore, the first epoch's source", sources: []uint64{1}, counted: []uint64{1}, passed: []uint64{2}, noConsumer: true},
		{name: "no restore, ENVOY_NOTIFICATIONS restored twice", sources: []uint64{3}, counted: []uint64{1, 2, 3}, passed: []uint64{4}, noConsumer: true},
		{name: "a bucket restore began epoch 2, sourced through it", restore: 2, sources: []uint64{2}, counted: []uint64{2}, passed: []uint64{1, 3}},
		{name: "a bucket restore began epoch 2, ENVOY_NOTIFICATIONS restored twice since", restore: 2, sources: []uint64{4}, counted: []uint64{2, 3, 4}, passed: []uint64{1, 5}},
		{name: "a bucket restore began epoch 2, the earlier consumer attached again beside it", restore: 2, sources: []uint64{2, 1}, counted: []uint64{2}, passed: []uint64{1, 3}},
		{name: "a bucket restore began epoch 3, no consumer named yet", restore: 3, counted: []uint64{3}, passed: []uint64{1, 2, 4}},
	} {
		t.Run(row.name, func(t *testing.T) {
			epoch, err := headEpochOf(bucketAfterRestore(t, row.restore), sourcing(row.sources...))
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range row.counted {
				if !epoch.current(throughEpoch(n)) {
					t.Errorf("a record of epoch %d does not count", n)
				}
			}
			for _, n := range row.passed {
				if epoch.current(throughEpoch(n)) {
					t.Errorf("a record of epoch %d counts", n)
				}
			}
			if got := epoch.current(headRecord{seq: 90, revision: 50}); got != row.noConsumer {
				t.Errorf("a record that names no consumer counts %v, want %v", got, row.noConsumer)
			}
		})
	}
	t.Run("a source below the bucket's restore", func(t *testing.T) {
		if epoch, err := headEpochOf(bucketAfterRestore(t, 3), sourcing(2)); err == nil {
			t.Fatalf("a source of epoch 2 under a bucket restore that began epoch 3 was read as %+v, want an error", epoch)
		}
	})
	t.Run("a source epoch past the native JSON integer", func(t *testing.T) {
		for _, epoch := range []uint64{native.JSONSequenceMax + 1, math.MaxUint64} {
			consumer := "envoy_context_heads_" + strconv.FormatUint(epoch, 10)
			if got, _, err := contextstate.SourceEpoch(headSources(sourcing(epoch).Sources)); err == nil || !strings.Contains(err.Error(), consumer) {
				t.Errorf("a source through %s read as epoch %d (%v), want an error naming the consumer", consumer, got, err)
			}
		}
	})
	t.Run("a source more epochs past the bucket's restore than a landing hashes", func(t *testing.T) {
		const restore = 2
		if _, err := headEpochOf(bucketAfterRestore(t, restore), sourcing(restore+maxHeadEpochs-1)); err != nil {
			t.Fatalf("a source %d epochs from the bucket's restore through its own: %v", maxHeadEpochs, err)
		}
		past := uint64(restore + maxHeadEpochs)
		consumer := "envoy_context_heads_" + strconv.FormatUint(past, 10)
		if epoch, err := headEpochOf(bucketAfterRestore(t, restore), sourcing(past)); err == nil || !strings.Contains(err.Error(), consumer) {
			t.Errorf("a source through %s, %d epochs from the bucket's restore at %d, read as %d hashes (%v), want an error naming the consumer", consumer, maxHeadEpochs+1, restore, len(epoch.hashes), err)
		}
	})
}

// A landing reads a record of the bucket's source in its cross-account form only under the external
// API prefix that ENVOY_NOTIFICATIONS's source of the bucket names, and in its direct form whatever
// that source names, since a record sourced before the bucket moved into another account stays.
func TestALandingReadsTheCrossAccountFormUnderTheSourcesAPIPrefix(t *testing.T) {
	consumer := contextstate.SourceHash("envoy_context_heads_1")
	direct := contextRecordsStream + ":C=" + consumer
	cross := contextRecordsStream + ":" + contextstate.SourceHash("JS.store.API") + ":C=" + consumer
	other := contextRecordsStream + ":" + contextstate.SourceHash("JS.other.API") + ":C=" + consumer
	for _, row := range []struct {
		name, prefix, first string
		counted             bool
	}{
		{"the direct form under no prefix", "", direct, true},
		{"the direct form under the source's prefix", "JS.store.API", direct, true},
		{"the cross-account form under the source's prefix", "JS.store.API", cross, true},
		{"the cross-account form under no prefix", "", cross, false},
		{"the cross-account form under another prefix", "JS.store.API", other, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			notifications := sourcing(1)
			notifications.Sources[0].APIPrefix = row.prefix
			epoch, err := headEpochOf(bucketAfterRestore(t, 0), notifications)
			if err != nil {
				t.Fatal(err)
			}
			value := row.first + " 7 > > $KV.envoy_context_records.h.sync"
			revision, hash, ok := sourceOrigin(map[string][]string{streamSourceHeader: {value}}, epoch.apiPrefix)
			if counted := ok && revision == 7 && epoch.current(headRecord{epoch: hash}); counted != row.counted {
				t.Errorf("the record %q under a source of prefix %q reads as revision %d of %q, %v, and counts %v; want counted %v", value, row.prefix, revision, hash, ok, counted, row.counted)
			}
		})
	}
}
