package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
)

// PublishCICopyWithin holds the first CI copy as PublishStoredEachWithin holds a copy on the copy
// stream: the listener stores each copy for the copy stream's epoch that its receipts name
// (bus.Client.PublishCICopyWithin), so the copy does not pass through PublishStoredEachWithin here.
func (p *intakeReplayCopyPublisher) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, id string, epoch int64, published func(string, bool, bool, int)) (uint64, error) {
	if p.writes.Add(1) != 1 {
		return p.Client.PublishCICopyWithin(ctx, item, id, epoch, published)
	}
	seq, err := p.Client.PublishCICopyWithin(ctx, item, id, epoch, published)
	p.entered <- err
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-p.release:
		return seq, err
	}
}
