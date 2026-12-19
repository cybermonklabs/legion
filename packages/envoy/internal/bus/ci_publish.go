package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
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

// ciStoredMessageAPI is the JetStream API subject of a stored-message read of
// topology.CIEventsStream, the one call of that stream natsgrant.WebhookListener holds beside its
// info and create.
const ciStoredMessageAPI = "$JS.API.STREAM.MSG.GET." + topology.CIEventsStream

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

// SettleCIDuplicate checks ack, the stream's answer to a PublishCI of item, where it is a duplicate
// (republishPastPlants): the copy it names is read with StoredCI, and it is item's own where
// foreignCICopy finds nothing that differs; otherwise item is published again as PublishCI does,
// with PublishCI's answers, under contracts.CIRepublishMsgID(item.SourceEventID, the copy's
// sequence). It returns the answer that stands, whether it published item again, and the error of a
// read or a publish that failed, or ErrPlantedDuplicate. A duplicate's copy that is item's own is an
// earlier attempt of the delivery whose answer was lost, or, where the answer is Resent, this
// publish's own first send.
func (c *Client) SettleCIDuplicate(ctx context.Context, item contracts.Envelope, ack StoredAck) (StoredAck, bool, error) {
	return c.republishPastPlants(ctx, item.SourceEventID, ack, c.StoredCI,
		func(stored StoredMessage, sentUnder string) string { return foreignCICopy(stored, item, sentUnder) },
		contracts.CIRepublishMsgID,
		func(id string) (StoredAck, error) { return c.publishCI(ctx, item, id) })
}

// foreignCICopy says why stored, the copy the CI events stream answered a publish of item under
// sentUnder as a duplicate of, is not the publisher's own, or answers "" where it is. Its own copy
// carries no header the server writes on a copy of a direct get or a republish
// (StoredMessage.DirectGetHeader), sentUnder as its Nats-Msg-Id, and item's topic as its subject,
// and holds item's envelope in every field but the event id, the trace id and the time, which are
// the earlier attempt's own. A copy a user planted that holds the same envelope under the same id
// carries the same fact under the same dedupe key, which readers apply once.
func foreignCICopy(stored StoredMessage, item contracts.Envelope, sentUnder string) string {
	if name := stored.DirectGetHeader(); name != "" {
		return "it carries " + name + ", which the server sets on a copy of a direct get or a republish"
	}
	if stored.MsgID != sentUnder {
		return fmt.Sprintf("its Nats-Msg-Id is %q", stored.MsgID)
	}
	if stored.Subject != item.Topic {
		return "it is stored on " + stored.Subject
	}
	var held contracts.Envelope
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		return "its body is no envelope"
	}
	held.EventID, held.TraceID, held.IssuedAt = item.EventID, item.TraceID, item.IssuedAt
	if !reflect.DeepEqual(held, item) {
		return "its envelope is not the delivery's: it differs in a field other than its event id, trace id and time"
	}
	return ""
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
	return c.storedMessage(ctx, ciStoredMessageAPI, struct {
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
