package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

var ErrBucketMissing = fmt.Errorf("bucket is missing; only `envoy-infra buckets create` creates it, with `--break-glass` until the auth service's cutover, and needs no writer stopped: %w", nats.ErrBucketNotFound)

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
	return openCopiedBucket(ctx, conn, js, bucket, replicas, openOrCreate)
}

func CreateMissingCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, bucket, replicas, createOnly)
}

func openCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int, mode bucketOpen) (KeyValue, error) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return KeyValue{}, fmt.Errorf("bucket %q is outside the operator-managed set", bucket)
	}
	owner := clientOwning(conn)
	return openKeyValue(ctx, owner.log(), owner.ownStartGuard(), owner, conn, js, &config, mode)
}

func CopiedBucketStreamConfig(bucket string, replicas int, serverVersion string) (nats.StreamConfig, bool) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return nats.StreamConfig{}, false
	}
	stream, err := bucketStreamConfig(&config, serverVersion)
	if err != nil {
		return nats.StreamConfig{}, false
	}
	return *stream, true
}

func ServedStreamConfig(ctx context.Context, conn *nats.Conn, stream string) (jetstream.StreamConfig, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	subject := jsAPI("STREAM.INFO", stream)
	owner := clientOwning(conn)
	config, err := refusedByMatch(owner, conn, subjectIs(subject), func() (jetstream.StreamConfig, error) {
		answer, err := conn.RequestWithContext(ctx, subject, nil)
		if err != nil {
			return jetstream.StreamConfig{}, namedOn(ctx, conn, err)
		}
		config, err := servedStreamConfig(answer.Data)
		eventline.APIError("ServedStreamConfig", "STREAM.INFO", err)
		if err != nil {
			return jetstream.StreamConfig{}, err
		}
		return config, RefuseOtherStream(stream, config.Name)
	}, nil, subject)
	return answeredDefinitely(ctx, definiteOwner(owner, conn), config, err, func(ctx context.Context, nc *nats.Conn) (jetstream.StreamConfig, error) {
		answer, err := askDefinitely(ctx, nc, &nats.Msg{Subject: subject}, nil)
		if err != nil {
			return jetstream.StreamConfig{}, err
		}
		config, err := servedStreamConfig(answer.Data)
		if err != nil {
			return jetstream.StreamConfig{}, err
		}
		return config, RefuseOtherStream(stream, config.Name)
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
