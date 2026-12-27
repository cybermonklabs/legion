package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// PublishGithubRate stores a process rate report under its existing identity within the rate-publication bound.
func (p *Publisher) PublishGithubRate(ctx context.Context, item listenerwire.Envelope) (StoredAck, error) {
	if item.SourceEventID == "" {
		return StoredAck{}, ErrNoPublicationID
	}
	ack, err := p.client.PublishGithubRate(ctx, item)
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

// ClickHouseDurableReads checks that ClickHouse's existing durable reads the rate-report lane.
func (p *Publisher) ClickHouseDurableReads(ctx context.Context) error {
	return p.client.ClickHouseDurableReads(ctx)
}

var ErrClickHouseDurableUnread error = bus.ErrClickHouseDurableUnread
