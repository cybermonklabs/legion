package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"sync"
	"weak"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var fixtureConns sync.Map

func CreateCopiedBucketsOn(conn *nats.Conn) {
	key := weak.Make(conn)
	if _, marked := fixtureConns.LoadOrStore(key, struct{}{}); !marked {
		runtime.AddCleanup(conn, func(key weak.Pointer[nats.Conn]) { fixtureConns.Delete(key) }, key)
	}
}

var ErrBucketMissing = fmt.Errorf("bucket is missing; only `envoy-infra buckets create` creates it, and needs no writer stopped: %w", nats.ErrBucketNotFound)

var ErrBucketExists = errors.New("bucket exists; a create-only open creates only a missing bucket, and leaves one that is there as it is")

type BucketExistsReply struct {
	data []byte
}

func (*BucketExistsReply) Error() string { return ErrBucketExists.Error() }

func (*BucketExistsReply) Unwrap() error { return ErrBucketExists }

func (r *BucketExistsReply) StreamConfig() (jetstream.StreamConfig, error) {
	return servedStreamConfig(r.data)
}

func CreateCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return KeyValue{}, fmt.Errorf("%s is no bucket a listener copies", bucket)
	}
	return RecreateCopiedBucket(ctx, conn, js, config, nil)
}

// RecreateCopiedBucket makes a copied bucket of config whose stream carries metadata, and opens one
// that is there. `envoy-infra buckets recreate` calls it right after its delete inside the writer
// hold, where a bucket found there is the one an earlier send of its own create made.
func RecreateCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config nats.KeyValueConfig, metadata map[string]string) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, config, openOrCreate, metadata)
}

func CreateMissingCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config nats.KeyValueConfig, metadata map[string]string) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, config, createOnly, metadata)
}

func openCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config nats.KeyValueConfig, mode bucketOpen, metadata map[string]string) (KeyValue, error) {
	if !slices.Contains(CopiedBuckets(), config.Bucket) {
		return KeyValue{}, fmt.Errorf("%s is no bucket a listener copies", config.Bucket)
	}
	owner := clientOwning(conn)
	return openKeyValue(withWaitClock(ctx, owner.ownClock()), owner.log(), owner.ownStartGuard(), owner, conn, js, &config, mode, metadata)
}

func CopiedBucketStreamConfig(bucket string, replicas int, serverVersion string) (nats.StreamConfig, bool) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return nats.StreamConfig{}, false
	}
	return CreatedCopiedBucketStream(config, nil, serverVersion)
}

// CreatedCopiedBucketStream is the stream CreateMissingCopiedBucket makes of config and metadata on
// a server reporting serverVersion: config made into a stream as nats.go's CreateKeyValue makes it
// (bucketStreamConfig), so its subjects, discard policy and direct get among the rest, with
// metadata. `envoy-infra buckets create` compares a bucket the server holds against it. It is false
// when config's bucket is no copied bucket, or nats.go refuses config.
func CreatedCopiedBucketStream(config nats.KeyValueConfig, metadata map[string]string, serverVersion string) (nats.StreamConfig, bool) {
	if !slices.Contains(CopiedBuckets(), config.Bucket) {
		return nats.StreamConfig{}, false
	}
	stream, err := bucketStreamConfig(&config, serverVersion)
	if err != nil {
		return nats.StreamConfig{}, false
	}
	stream.Metadata = maps.Clone(metadata)
	return *stream, true
}

func ServedStreamConfig(ctx context.Context, conn *nats.Conn, stream string) (jetstream.StreamConfig, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	subject := jsAPI("STREAM.INFO", stream)
	return refusedBy(clientOwning(conn), []string{subject}, func() (jetstream.StreamConfig, error) {
		answer, err := conn.RequestWithContext(ctx, subject, nil)
		if err != nil {
			return jetstream.StreamConfig{}, namedOn(ctx, conn, err)
		}
		return servedStreamConfig(answer.Data)
	})
}

func servedStreamConfig(answer []byte) (jetstream.StreamConfig, error) {
	var reply struct {
		Error  *nats.APIError  `json:"error"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(answer, &reply); err != nil {
		return jetstream.StreamConfig{}, err
	}
	if reply.Error != nil {
		if errors.Is(reply.Error, nats.ErrStreamNotFound) {
			return jetstream.StreamConfig{}, nats.ErrStreamNotFound
		}
		return jetstream.StreamConfig{}, reply.Error
	}
	decoder := json.NewDecoder(bytes.NewReader(reply.Config))
	decoder.DisallowUnknownFields()
	var config jetstream.StreamConfig
	if err := decoder.Decode(&config); err != nil {
		return jetstream.StreamConfig{}, fmt.Errorf("decode the stream's configuration with every field the server answers: %w", err)
	}
	return config, nil
}
