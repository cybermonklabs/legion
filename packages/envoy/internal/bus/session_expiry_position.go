package bus

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
)

// SessionExpiryPosition reads the consumer before the stream's front and rejects a replaced stream.
// ConsumerInfo.TimeStamp is the consumer leader's clock, not the listener's clock.
func (c *Client) SessionExpiryPosition(ctx context.Context, sessionID string) (*jetstream.ConsumerInfo, ExpiryStreamState, error) {
	before, err := c.ExpiryStream(ctx)
	if err != nil {
		return nil, ExpiryStreamState{}, err
	}
	info, err := c.sessionReader().Info(ctx, sessionID)
	if err != nil {
		return nil, ExpiryStreamState{}, err
	}
	after, err := c.ExpiryStream(ctx)
	if err != nil {
		return nil, ExpiryStreamState{}, err
	}
	if before.StreamID != after.StreamID {
		return nil, ExpiryStreamState{}, fmt.Errorf("bus: notification stream changed while reading the expiry position of session %s", sessionID)
	}
	return info, after, nil
}
