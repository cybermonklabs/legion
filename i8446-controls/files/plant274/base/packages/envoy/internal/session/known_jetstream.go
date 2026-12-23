package session

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func knownJetStream(conn *nats.Conn, wait time.Duration) (nats.JetStreamContext, error) {
	// The planted regression of row 274: the lookup waits the owning client's request wait and
	// reads no refusal, in place of the open wait.
	return bus.JetStreamOn(conn, nats.MaxWait(bus.PlantedOwningJetStreamWait(conn)))
}
