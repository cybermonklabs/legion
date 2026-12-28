package kvask

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

const askWriter = "ci_read_request"

// AskOption configures Ask.
type AskOption func(*askOptions)

type askOptions struct {
	unreadable *metrics.Counter
}

// WithUnreadableSubjects names the process's envoy_unreadable_subject_total counter
// (bus.RegisterUnreadableSubjects), which Ask's guard counts on under kv's stream and the writer
// ci_read_request. Ask exports that series at 0 before its guard reads. An ask without it counts
// nothing.
func WithUnreadableSubjects(counter *metrics.Counter) AskOption {
	return func(o *askOptions) { o.unreadable = counter }
}

// Ask puts request under its head's ask key in kv, through the guard of a write that expects its
// key empty (the bus's CreateIfAbsent), whose reads of kv's stream it sends on conn: it answers
// true where it wrote the ask, at expected 0 or over a delete or purge marker, and false where an
// ask already waits. Every other answer of the guard, a key the stream's leader lists but cannot
// read among them, is an error, and the ask is not written.
func Ask(ctx context.Context, conn *nats.Conn, kv jetstream.KeyValue, request cievidence.ReadRequest, opts ...AskOption) (bool, error) {
	var o askOptions
	for _, opt := range opts {
		opt(&o)
	}
	value, err := cievidence.EncodeReadRequest(request)
	if err != nil {
		return false, err
	}
	key := cievidence.AskKey(request.Head)
	stream, subject := "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key
	api := bus.JetStreamAPI{Requests: bus.ConnRequester{Conn: conn}, Unreadable: o.unreadable}
	api.RegisterUnreadableSeries(bus.UnreadableSeries{Stream: stream, Writer: askWriter})
	_, err = bus.CreateIfAbsent(ctx, api, stream, subject, askWriter, func(ctx context.Context, expected uint64) (uint64, error) {
		return kv.Update(ctx, key, value, expected)
	})
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, bus.ErrSubjectExists):
		return false, nil
	}
	return false, fmt.Errorf("kvask: ask a read of %s: %w", request.Head, err)
}
