package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

const ciPublishBound = 2 * time.Second

func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.publishOnOwnID(ctx, item, topology.CIEventsStream, ciPublishBound)
}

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
	return c.publishStoredEnvelope(ctx, item.Topic, item, item.SourceEventID, header, nil)
}

type APIRequester struct{ client *Client }

func (c *Client) APIRequester() APIRequester { return APIRequester{client: c} }

func (r APIRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return r.client.requestConfirmed(ctx, subject, data)
}

// StreamsOperatorMade reports whether c started beside the auth service with its streams made by
// the operator (StreamsOperatorMadeEnvVar), a start that makes no stream.
func (c *Client) StreamsOperatorMade() bool { return c.operatorMade }

func (c *Client) StartHangGuard() time.Duration { return c.ownStartGuard() }
