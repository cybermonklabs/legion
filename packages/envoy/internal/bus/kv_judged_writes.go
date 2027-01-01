package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// judgedWrites judges the acknowledgement of each write of a value. It sends the write itself, since
// jetstream.KeyValue gives back only the number in an acknowledgement, and not the stream that it names.
type judgedWrites struct {
	jetstream.KeyValue
	streams      jetstream.JetStream
	newestMarker func(ctx context.Context, key string) (uint64, error)
}

func (w judgedWrites) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return w.publish(ctx, key, value, 0)
}

func (w judgedWrites) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := w.publish(ctx, key, value, last, jetstream.WithExpectLastSequencePerSubject(last))
	if isWrongLastSequence(err) {
		return 0, fmt.Errorf("%w: %w", err, jetstream.ErrKeyRevisionMismatch)
	}
	return revision, err
}

func (w judgedWrites) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if len(opts) > 0 {
		return w.KeyValue.Create(ctx, key, value, opts...)
	}
	return createOverMarker(
		func(last uint64) (uint64, error) { return w.Update(ctx, key, value, last) },
		func() (uint64, error) { return w.newestMarker(ctx, key) })
}

func (w judgedWrites) publish(ctx context.Context, key string, value []byte, last uint64, opts ...jetstream.PublishOpt) (uint64, error) {
	if !natsKeyValid(key) {
		return 0, jetstream.ErrInvalidKey
	}
	ack, err := w.streams.PublishMsg(ctx, &nats.Msg{Subject: "$KV." + w.Bucket() + "." + key, Data: value}, opts...)
	if err == nil {
		err = RefuseCrossedAck(ack, "KV_"+w.Bucket(), last)
	}
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

// RefuseCrossedAck compares an acknowledgement with the write that it answers: a write to stream by someone who
// knew of number known there. The acknowledgement of another write to the same stream passes where its number is
// higher, since nothing in it shows whose it is.
func RefuseCrossedAck(ack *jetstream.PubAck, stream string, known uint64) error {
	if ack.Stream != stream || ack.Sequence <= known {
		return fmt.Errorf("%w: a write to %s above %d was answered with %d of %s", ErrOtherAnswer, stream, known, ack.Sequence, ack.Stream)
	}
	return nil
}

func createOverMarker(update func(last uint64) (uint64, error), newestMarker func() (uint64, error)) (uint64, error) {
	revision, err := update(0)
	if err == nil {
		return revision, nil
	}
	if marker, readErr := newestMarker(); readErr == nil && marker > 0 {
		return update(marker)
	}
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return 0, fmt.Errorf("%w: %w", err, jetstream.ErrKeyExists)
	}
	return 0, err
}
