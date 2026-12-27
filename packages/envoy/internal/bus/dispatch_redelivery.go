package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// OpenRedeliveryBucket opens the webhook redelivery sweep's bucket on c's connection, creating it
// on first use with replicas copies and raising one found with fewer (EnsureKeyValue).
func (c *Client) OpenRedeliveryBucket(ctx context.Context, replicas int, retention time.Duration) (KeyValue, error) {
	if !c.Connected() {
		return KeyValue{}, errors.New("NATS is not connected, so the sweep's state cannot be opened yet")
	}
	kv, err := EnsureKeyValue(ctx, c.Connection(), c.JS(), &nats.KeyValueConfig{
		Bucket: WebhookRedeliveryBucket, TTL: retention, Storage: nats.FileStorage, Replicas: replicas,
	})
	if err != nil {
		return KeyValue{}, fmt.Errorf("open %s KV bucket: %w", WebhookRedeliveryBucket, err)
	}
	return kv, nil
}
