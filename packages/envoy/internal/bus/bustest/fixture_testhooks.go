//go:build testhooks

package bustest

import (
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func markFixture(conn *natsgo.Conn) { bus.CreateCopiedBucketsOn(conn) }
