package bus

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
)

func requestsUnder(ctx context.Context, js servedJetStream) servedJetStream {
	return contextRequests{servedJetStream: js, ctx: ctx}
}

type contextRequests struct {
	servedJetStream
	ctx context.Context
}

func (r contextRequests) with(opts []nats.JSOpt) []nats.JSOpt {
	return append(slices.Clone(opts), nats.Context(r.ctx))
}

func (r contextRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.servedJetStream.StreamInfo(stream, r.with(opts)...)
}

func (r contextRequests) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.servedJetStream.AddStream(cfg, r.with(opts)...)
}

func (r contextRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.servedJetStream.UpdateStream(cfg, r.with(opts)...)
}

func (r contextRequests) streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error) {
	return r.servedJetStream.streamInfoServed(stream, r.with(opts)...)
}

func (r contextRequests) updateStreamServed(cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return r.servedJetStream.updateStreamServed(cfg, settings, r.with(opts)...)
}

func (r contextRequests) PurgeStream(stream string, opts ...nats.JSOpt) error {
	return r.servedJetStream.PurgeStream(stream, r.with(opts)...)
}

func (r contextRequests) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return r.servedJetStream.ConsumerInfo(stream, consumer, r.with(opts)...)
}

func (r contextRequests) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return r.servedJetStream.UpdateConsumer(stream, cfg, r.with(opts)...)
}
