package bus

import (
	"github.com/nats-io/nats.go"
)

// natsgoClosedAnswer is the answer nats.go gives a request its connection's close or forced
// reconnect cut off (clearPendingRequestCalls closes the request's reply channel).
var natsgoClosedAnswer = nats.ErrConnectionClosed
