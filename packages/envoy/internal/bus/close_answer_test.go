package bus

import (
	"github.com/nats-io/nats.go"
)

var natsgoClosedAnswer = nats.ErrConnectionClosed
