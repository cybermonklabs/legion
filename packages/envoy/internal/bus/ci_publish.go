package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// CIEventsStream is the hub's stream of the CI lane (contracts.CITopicPrefix), a row of the
// topology table that the webhook listener creates when it is absent and never changes
// (cmd/listener's ensureCIEventsStream).
const CIEventsStream = topology.CIEventsStream

// ciPublishBound bounds a CI publish with every send of it: the webhook route answers GitHub only
// once it returns, and GitHub waits 10 s for a delivery's answer, so the publish and its sends
// again must end well inside that, before the route's other work.
const ciPublishBound = 2 * time.Second

// PublishCI publishes item, a CI-lane envelope (contracts.GithubWorkflowJobEnvelope or
// contracts.GithubCIMarkerEnvelope), on its own topic to CIEventsStream under the message id of
// GitHub's delivery GUID (item.SourceEventID), so the stream keeps one copy of a delivery sent
// again within its duplicate window, and returns the stream's acknowledgement. The publish expects
// that stream (nats.go's expected-stream header), so no other stream stores it. One
// ciPublishBound, within ctx, bounds it.
//
// A send the server answers "no response from stream" while CIEventsStream is there and captures
// the subject, as during a leader change of that stream, is sent again within that bound
// (sendStored, sentAgainWhileNoStream), a few times at most by that loop's growing pauses. Its
// answers are those of every stored publish (publishStoredEnvelope): ErrTooLarge for an envelope
// past the connected server's max payload, read from the server's INFO, before anything is sent;
// ErrInvalidSubject; ErrPublishDenied where the grant denies the subject;
// nats.ErrNoStreamResponse without ErrUnacknowledged when no stream took it; the server's refusals
// as *nats.APIError; and ErrUnacknowledged wrapping a failure after a send that may have reached
// the stream. A duplicate is no error: it comes back Duplicate. CIEventsStream discards its
// oldest messages at its byte limit, so a full stream refuses nothing.
func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, ciPublishBound)
	defer cancel()
	header := nats.Header{nats.ExpectedStreamHdr: []string{CIEventsStream}}
	return c.publishStoredEnvelope(ctx, item.Topic, item, item.SourceEventID, header)
}
