package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// ciPublishBound bounds a CI publish with every send of it, and a read of a message the CI events
// stream stores (StoredCI): the webhook route answers GitHub only once it returns, and GitHub waits
// 10 s for a delivery's answer, so the publish and its sends again must end well inside that,
// before the route's other work.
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
// past the connected server's max payload, read from the server's INFO, before anything is sent,
// and before the envelope is encoded where its payload alone is past it, since the encoding holds
// the payload and more, so a body of up to the webhook route's 25 MiB is not copied to be refused;
// ErrInvalidSubject; ErrPublishDenied where the grant denies the subject;
// nats.ErrNoStreamResponse without ErrUnacknowledged when no stream took it; the server's refusals
// as *nats.APIError; and ErrUnacknowledged wrapping a failure after a send that may have reached
// the stream. A duplicate is no error: it comes back Duplicate. topology.CIEventsStream discards its
// oldest messages at its byte limit, so a full stream refuses nothing.
func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.publishCI(ctx, item, item.SourceEventID)
}

// RepublishCI publishes item again as PublishCI does, with PublishCI's answers, under the message
// id contracts.CIRepublishMsgID(item.SourceEventID, planted) in place of item.SourceEventID: the
// webhook route's publish of a delivery whose PublishCI the stream answered as a duplicate of the
// copy at sequence planted, a copy that is not the route's own (internal/webhook's publishCILane).
func (c *Client) RepublishCI(ctx context.Context, item contracts.Envelope, planted uint64) (StoredAck, error) {
	return c.publishCI(ctx, item, contracts.CIRepublishMsgID(item.SourceEventID, planted))
}

// publishCI is PublishCI's publish of item under message id msgID.
func (c *Client) publishCI(ctx context.Context, item contracts.Envelope, msgID string) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, ciPublishBound)
	defer cancel()
	if maxPayload, known := advertisedMaxPayload(ctx, c.Connection()); known && int64(len(item.Payload)) > maxPayload {
		return StoredAck{}, fmt.Errorf("%w: a payload of %d bytes against the server's max payload of %d bytes",
			ErrTooLarge, len(item.Payload), maxPayload)
	}
	header := nats.Header{nats.ExpectedStreamHdr: []string{topology.CIEventsStream}}
	return c.publishStoredEnvelope(ctx, item.Topic, item, msgID, header)
}

// StoredCI reads the message topology.CIEventsStream holds at sequence seq, with that stream's
// stored-message get ($JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS, which natsgrant.WebhookListener
// holds): its subject, the time the stream stored it, its body and every header it was stored
// with. One ciPublishBound, within ctx, bounds it. Its errors are NextStoredMessage's: errors.Is
// matches nats.ErrMsgNotFound where the stream holds no message at seq, ErrPublishDenied where the
// connection's user may not make the read, and the connection's loss and ctx's end answer as there.
func (c *Client) StoredCI(ctx context.Context, seq uint64) (StoredMessage, error) {
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, ciPublishBound)
	defer cancel()
	return c.storedMessageOf(ctx, topology.CIEventsStream, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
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

// StartHangGuard is the start's hang guard of c, the bound of each step of a start that waits on
// the cluster (WithStartHangGuard): 36 s in every deployed build.
func (c *Client) StartHangGuard() time.Duration { return c.ownStartGuard() }
