package session

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// knownJetStream is the JetStream context one attempt to open the bucket asks through: its
// requests wait for wait (knownBucketOpenWait unless a test or a test build set another,
// WithKnownSessionOpenWait) rather than the 5 seconds nats.go gives its own by default
// (defaultRequestWait). It reports grant refusals immediately on a bus client's connection, and a
// request while nats.go reconnects fails as bus.ErrReconnecting rather than a missing server
// version.
func knownJetStream(conn *nats.Conn, wait time.Duration) (nats.JetStreamContext, error) {
	// The planted regression of row 274: the lookup waits the owning client's request wait and
	// reads no refusal, in place of the open wait.
	return bus.JetStreamOn(conn, nats.MaxWait(bus.PlantedOwningJetStreamWait(conn)))
}
