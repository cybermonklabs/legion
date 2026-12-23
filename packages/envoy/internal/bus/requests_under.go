package bus

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
)

func requestsUnder(ctx context.Context, js nats.JetStreamContext) nats.JetStreamContext {
	return contextRequests{JetStreamContext: js, ctx: ctx}
}

type contextRequests struct {
	nats.JetStreamContext
	ctx context.Context
}

func (r contextRequests) with(opts []nats.JSOpt) []nats.JSOpt {
	return append(slices.Clone(opts), nats.Context(r.ctx))
}

func (r contextRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.JetStreamContext.StreamInfo(stream, r.with(opts)...)
}

func (r contextRequests) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.JetStreamContext.AddStream(cfg, r.with(opts)...)
}

func (r contextRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.JetStreamContext.UpdateStream(cfg, r.with(opts)...)
}

func (r contextRequests) streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error) {
	return readServedStream(r.JetStreamContext, stream, r.with(opts)...)
}

func (r contextRequests) updateStreamServed(cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return updateServedStream(r.JetStreamContext, cfg, settings, r.with(opts)...)
}

func (r contextRequests) PurgeStream(stream string, opts ...nats.JSOpt) error {
	return r.JetStreamContext.PurgeStream(stream, r.with(opts)...)
}

func (r contextRequests) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return r.JetStreamContext.ConsumerInfo(stream, consumer, r.with(opts)...)
}

func (r contextRequests) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return r.JetStreamContext.UpdateConsumer(stream, cfg, r.with(opts)...)
}

func (r contextRequests) ConsumerNames(stream string, opts ...nats.JSOpt) <-chan string {
	return r.JetStreamContext.ConsumerNames(stream, r.with(opts)...)
}
