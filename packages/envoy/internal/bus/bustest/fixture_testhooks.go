//go:build testhooks

package bustest

import (
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func markFixture(conn *natsgo.Conn) { bus.CreateCopiedBucketsOn(conn) }
