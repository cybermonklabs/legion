package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// ciPublishBound bounds a CI publish with every send of it: the webhook route answers GitHub only
// once it returns, and GitHub waits 10 s for a delivery's answer, so the publish and its sends
// again must end well inside that, before the route's other work.
const ciPublishBound = 2 * time.Second

// PublishCI publishes item, a CI-lane envelope (contracts.GithubCIEnvelope or
// contracts.GithubCIMarkerEnvelope), on its own topic to topology.CIEventsStream under the message
// id of GitHub's delivery GUID (item.SourceEventID), so the stream keeps one copy of a delivery sent
// again within its duplicate window, and returns the stream's acknowledgement. The publish expects
// that stream (nats.go's expected-stream header), so no other stream stores it. One
// ciPublishBound, within ctx, bounds it.
//
// A send the server answers "no response from stream" while topology.CIEventsStream is there and captures
// the subject, as during a leader change of that stream, is sent again within that bound
// (sendStored, sentAgainWhileNoStream), a few times at most by that loop's growing pauses. Its
// answers are those of every stored publish (publishStoredEnvelope): ErrTooLarge for an envelope
// past the max payload every send of the client is held to (payloadLimit), before anything is sent,
// and before the envelope is encoded where its payload alone is past it, since the encoding holds
// the payload and more, so a body of up to the webhook route's 25 MiB is not copied to be refused;
// ErrInvalidSubject; ErrPublishDenied where the grant denies the subject;
// nats.ErrNoStreamResponse without ErrUnacknowledged when no stream took it; the server's refusals
// as *nats.APIError; and ErrUnacknowledged wrapping a failure after a send that may have reached
// the stream. A duplicate is no error: it comes back Duplicate. topology.CIEventsStream discards its
// oldest messages at its byte limit, so a full stream refuses nothing.
func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.publishOnOwnID(ctx, item, topology.CIEventsStream, ciPublishBound)
}

// publishOnOwnID publishes item on its own topic to stream under its own message id
// (item.SourceEventID), expecting stream (nats.go's expected-stream header), within bound of ctx:
// the body of PublishCI and PublishGithubRate. It refuses an envelope whose payload alone is past
// the connected server's max payload with ErrTooLarge before anything is sent.
func (c *Client) publishOnOwnID(ctx context.Context, item contracts.Envelope, stream string, bound time.Duration) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, bound)
	defer cancel()
	if maxPayload := c.payloadLimit(); maxPayload > 0 && int64(len(item.Payload)) > maxPayload {
		return StoredAck{}, fmt.Errorf("%w: a payload of %d bytes against the server's max payload of %d bytes",
			ErrTooLarge, len(item.Payload), maxPayload)
	}
	header := nats.Header{nats.ExpectedStreamHdr: []string{stream}}
	return c.publishStoredEnvelope(ctx, item.Topic, item, item.SourceEventID, header)
}

// APIRequester sends one JetStream API request at a time over a client's connection, as
// internal/topology's Requester takes them: each through requestConfirmed, so a request the
// connection's grant refuses ends at once with ErrPublishDenied naming the subject, rather than at
// the end of its wait as a request nothing answered.
type APIRequester struct{ client *Client }

// APIRequester is the requester that the webhook listener's start hands internal/topology's
// CreateOnly, over c's connection.
func (c *Client) APIRequester() APIRequester { return APIRequester{client: c} }

func (r APIRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return r.client.requestConfirmed(ctx, subject, data)
}

// StreamsOperatorMade reports whether c started with StreamsOperatorMadeEnvVar set, a start that
// makes no store.
func (c *Client) StreamsOperatorMade() bool { return c.operatorMade }

// StartHangGuard is the start's hang guard of c, the bound of each step of a start that waits on
// the cluster (WithStartHangGuard): 36 s in every deployed build.
func (c *Client) StartHangGuard() time.Duration { return c.ownStartGuard() }
