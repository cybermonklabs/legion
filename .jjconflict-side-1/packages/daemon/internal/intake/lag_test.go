package intake

import (
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// storedMessage is a delivery JetStream stored at stored, with pending more behind it, seen by a lag
// watch: it answers its metadata and its subject, and every other call fails the row by the call's
// name (unexpectedMessage), since watching a consumer's lag reads a delivery and ends none.
// delivered is JetStream's count of its deliveries, this one included; 0 reads as its first.
type storedMessage struct {
	unexpectedMessage
	stored    time.Time
	pending   uint64
	delivered uint64
}

var _ jetstream.Msg = storedMessage{}

func (m storedMessage) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Timestamp: m.stored, NumPending: m.pending, NumDelivered: max(m.delivered, 1), Sequence: jetstream.SequencePair{Stream: 1013506}}, nil
}

func (storedMessage) Subject() string { return "notifications.github.acme.widgets.push.branch.main" }
