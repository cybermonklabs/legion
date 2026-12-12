package bus

import (
	"fmt"

	"github.com/nats-io/nats.go"
)

// ErrBucketMissing is a bucket a start's open found missing (OpenKeyValueAtStart). No serving
// program creates a bucket: the provisioning step does, so the open reports it and repairs
// nothing. It wraps nats.ErrBucketNotFound, so a caller that reads that error reads this one too.
var ErrBucketMissing = fmt.Errorf("bucket is missing; no listener creates it: `envoy-infra topology apply` makes it on a hub that runs no hold, and `envoy-infra buckets create` inside a buckets-create hold on one that does: %w", nats.ErrBucketNotFound)
