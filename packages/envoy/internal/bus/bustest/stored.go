package bustest

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/streamfloor"
)

// NextStored is the first message on subject at or after seq, read through the floored reader
// (bus.Client.NextStoredMessageAbove) with a floor read now within streamfloor.Default, which a
// test's stream, far inside those bounds, admits from its first sequence on.
func NextStored(ctx context.Context, client *bus.Client, subject string, seq uint64) (bus.StoredMessage, error) {
	floor, err := client.ReadFloorNow(ctx, streamfloor.Default())
	if err != nil {
		return bus.StoredMessage{}, err
	}
	return client.NextStoredMessageAbove(ctx, floor, subject, seq)
}
