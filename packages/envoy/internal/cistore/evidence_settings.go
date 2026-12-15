package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

// EvidenceBucketConfig is the CI evidence bucket's whole row, the one topology.Declared() holds for
// cievidence.EvidenceBucketName and the topology service makes the bucket from: its backing stream
// is KV_<bucket> on the subjects $KV.<bucket>.>, on file storage, with three copies, one value of
// each key, a physical MaxAge of the seven days a head's evidence lives after its last source change
// and a day's backstop, no subject-delete-marker TTL, every stored value within
// maxEvidenceValueBytes (below the server's payload limit), and the byte limit D16's formula gives
// from the measured inputs. A KV bucket discards new values at its limits, so a full bucket keeps
// every value it accepted and answers the refusal.
//
// The listener and Dispatch's CI writer compare the bucket they open with it (OpenEvidenceBucket,
// EvidenceBucketReady), and the test command natsd makes its test bucket from it (-ci-evidence),
// reducing only the copies and the byte limit. No serving process makes or updates the bucket.
func EvidenceBucketConfig() jetstream.KeyValueConfig {
	for _, store := range topology.Declared() {
		if row := store.Bucket; row != nil && row.Bucket == cievidence.EvidenceBucketName {
			return jetstream.KeyValueConfig{
				Bucket:       row.Bucket,
				History:      row.History,
				TTL:          row.TTL,
				MaxValueSize: row.MaxValueSize,
				MaxBytes:     row.MaxBytes,
				Storage:      jetstream.StorageType(row.Storage),
				Replicas:     row.Replicas,
			}
		}
	}
	panic("cistore: topology.Declared() holds no row of the bucket " + cievidence.EvidenceBucketName)
}

// The reasons an evidence bucket is not ready (OpenEvidenceBucket): it does not exist, the
// connection's grant refuses its lookup, or a setting that decides how the store behaves differs
// from EvidenceBucketConfig's (EvidenceBucketReady).
var (
	ErrEvidenceBucketAbsent  = errors.New("the CI evidence bucket " + cievidence.EvidenceBucketName + " does not exist")
	ErrEvidenceBucketRefused = errors.New("NATS refused the lookup of the CI evidence bucket " + cievidence.EvidenceBucketName)
	ErrEvidenceBucketDiffers = errors.New("the CI evidence bucket " + cievidence.EvidenceBucketName + " differs from its row")
)

// EvidenceBucketReady answers nil when stream, the configuration of a bucket's backing stream as
// the server reports it, holds every setting of EvidenceBucketConfig that decides how the store
// behaves: the backing stream and its subjects, the storage, the history, the MaxAge, the
// subject-delete-marker TTL, the discard policy and the stored-value bound. Its byte limit must be
// finite, above zero, and it must report at least one copy. The number of copies and the byte
// limit's value are capacity, which the checks that read the applied bucket hold, so a bucket of
// one copy on a server in no cluster, or of a test's byte limit, is ready. Otherwise it answers
// ErrEvidenceBucketDiffers, naming each setting that differs with the value it holds and the one
// the row answers.
func EvidenceBucketReady(stream jetstream.StreamConfig) error {
	row := EvidenceBucketConfig()
	var differs []string
	differ := func(setting string, got, want any) {
		differs = append(differs, fmt.Sprintf("%s %v, want %v", setting, got, want))
	}
	if name := "KV_" + row.Bucket; stream.Name != name {
		differ("backing stream", stream.Name, name)
	}
	if subjects := []string{"$KV." + row.Bucket + ".>"}; !slices.Equal(stream.Subjects, subjects) {
		differ("subjects", stream.Subjects, subjects)
	}
	if stream.Storage != row.Storage {
		differ("storage", stream.Storage, row.Storage)
	}
	if stream.MaxMsgsPerSubject != int64(row.History) {
		differ("history", stream.MaxMsgsPerSubject, row.History)
	}
	if stream.MaxAge != row.TTL {
		differ("MaxAge", stream.MaxAge, row.TTL)
	}
	if stream.SubjectDeleteMarkerTTL != row.LimitMarkerTTL {
		differ("subject-delete-marker TTL", stream.SubjectDeleteMarkerTTL, row.LimitMarkerTTL)
	}
	if stream.Discard != jetstream.DiscardNew {
		differ("discard policy", stream.Discard, jetstream.DiscardNew)
	}
	if stream.MaxMsgSize != row.MaxValueSize {
		differ("stored-value bound", stream.MaxMsgSize, row.MaxValueSize)
	}
	if stream.MaxBytes <= 0 {
		differ("byte limit", stream.MaxBytes, "a finite limit above 0")
	}
	if stream.Replicas < 1 {
		differ("copies", stream.Replicas, "at least 1")
	}
	if len(differs) > 0 {
		return fmt.Errorf("%w: %s", ErrEvidenceBucketDiffers, strings.Join(differs, "; "))
	}
	return nil
}

// OpenEvidenceBucket opens the CI evidence bucket on conn, through js, for the listener's store
// (WithEvidenceBucket) and Dispatch's writer (WithWriterEvidenceBucket): a lookup of the existing
// bucket (bus.OpenKeyValue), which creates and updates nothing, then a read of its backing
// stream's configuration, held to EvidenceBucketReady. It answers the handle only for a bucket
// found ready. Otherwise its error says why: ErrEvidenceBucketAbsent; ErrEvidenceBucketRefused,
// for a lookup the connection's grant refuses, which the server names at once on a bus.Client's
// connection (bus.ErrPublishDenied); ErrEvidenceBucketDiffers, naming each setting that differs;
// or, wrapping none of the three, the lookup's own failure, such as an unanswered request or a
// reconnect, which a later lookup may not meet. ctx bounds the lookup, and each request is bounded
// by bus.RequestTimeout as well.
func OpenEvidenceBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) (bus.KeyValue, error) {
	kv, err := bus.OpenKeyValue(ctx, conn, js, cievidence.EvidenceBucketName)
	if err != nil {
		return bus.KeyValue{}, evidenceLookupError(err)
	}
	reading, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	stream, err := kv.Streams().Stream(reading, evidenceStream)
	if err != nil {
		return bus.KeyValue{}, evidenceLookupError(err)
	}
	if err := EvidenceBucketReady(stream.CachedInfo().Config); err != nil {
		return bus.KeyValue{}, err
	}
	return kv, nil
}

// evidenceLookupError is err, a failed lookup of the evidence bucket or of its backing stream, with
// its reason named (OpenEvidenceBucket). A stream that keeps no value of a key, which no KV lookup
// takes for a bucket (nats.ErrBadBucket), is a history that differs.
func evidenceLookupError(err error) error {
	switch {
	case errors.Is(err, nats.ErrBucketNotFound), errors.Is(err, jetstream.ErrBucketNotFound),
		errors.Is(err, nats.ErrStreamNotFound), errors.Is(err, jetstream.ErrStreamNotFound):
		return fmt.Errorf("%w: %w", ErrEvidenceBucketAbsent, err)
	case errors.Is(err, bus.ErrPublishDenied), errors.Is(err, nats.ErrPermissionViolation):
		return fmt.Errorf("%w: %w", ErrEvidenceBucketRefused, err)
	case errors.Is(err, nats.ErrBadBucket), errors.Is(err, jetstream.ErrBadBucket):
		return fmt.Errorf("%w: history below 1, want %d: %w", ErrEvidenceBucketDiffers, EvidenceBucketConfig().History, err)
	}
	return fmt.Errorf("look up the CI evidence bucket %s: %w", cievidence.EvidenceBucketName, err)
}
