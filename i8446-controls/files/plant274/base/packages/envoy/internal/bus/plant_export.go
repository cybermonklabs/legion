package bus

import (
	"time"

	"github.com/nats-io/nats.go"
)

// PlantedOwningJetStreamWait is the request wait of the client that owns conn (jetStreamWait), for
// row 274's planted regression only.
func PlantedOwningJetStreamWait(conn *nats.Conn) time.Duration {
	return clientOwning(conn).jetStreamWait()
}
