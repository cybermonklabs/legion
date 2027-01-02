//go:build testhooks

package bustest

import (
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

func markFixture(conn *natsgo.Conn) { bus.CreateCopiedBucketsOn(conn) }
