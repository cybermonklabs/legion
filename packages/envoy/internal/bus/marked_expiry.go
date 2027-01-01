package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/topology"
)

func (c *Client) publishMarkedExpiry(ctx context.Context, notice KeptCopyExpiry) error {
	streamID, err := c.StreamID(ctx)
	if err != nil {
		return fmt.Errorf("read the identity of the parked copy's stream: %w", err)
	}
	notice.SourceStreamID = streamID
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the marked expiry of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	header := msgIDHeader(c.storageID("marked-expiry", "envoy.marked-expiry.v1."+streamID+"."+KeptExpiryMsgID(notice.Role, notice.Sequence)))
	header.Set(nats.ExpectedStreamHdr, topology.KeptNoticesStream)
	_, err = c.publishStoredRaw(ctx, topology.MarkedExpirySubject, data, header)
	return err
}

// MarkedExpiryDelivery carries one stored notice and its acknowledgement on Dispatch's marked expiry
// durable (topology.MarkedExpiryDurable) on the kept-notices stream (topology.KeptNoticesStream).
type MarkedExpiryDelivery struct {
	Notice StoredMessage
	msg    jetstream.Msg
}

// Ack tells the durable the caller committed the notice, so the durable delivers it no more. The
// notice stays in the stream until its age ends (topology's keptNotices row).
func (m MarkedExpiryDelivery) Ack(ctx context.Context) error { return m.msg.DoubleAck(ctx) }

// ReadMarkedExpiries pulls the marked expiry notices currently available on Dispatch's durable of
// them, whose filter is topology.MarkedExpirySubject alone: it never returns a kept notice of
// topology.KeptNoticesSubjects.
func (c *Client) ReadMarkedExpiries(ctx context.Context, limit int) ([]MarkedExpiryDelivery, error) {
	if err := c.connForRequest(ctx); err != nil {
		return nil, err
	}
	js, err := jetstream.New(c.Connection())
	if err != nil {
		return nil, err
	}
	consumer, err := js.Consumer(ctx, topology.KeptNoticesStream, topology.MarkedExpiryDurable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	batch, err := consumer.FetchNoWait(limit)
	if err != nil {
		return nil, err
	}
	var deliveries []MarkedExpiryDelivery
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case msg, ok := <-batch.Messages():
			if !ok {
				return deliveries, batch.Error()
			}
			meta, err := msg.Metadata()
			if err != nil {
				return nil, err
			}
			if meta.Stream != topology.KeptNoticesStream || meta.Consumer != topology.MarkedExpiryDurable || meta.Sequence.Stream == 0 {
				return nil, fmt.Errorf("marked expiry arrived from stream %s consumer %s at sequence %d", meta.Stream, meta.Consumer, meta.Sequence.Stream)
			}
			deliveries = append(deliveries, MarkedExpiryDelivery{
				Notice: StoredMessage{Sequence: meta.Sequence.Stream, Subject: msg.Subject(), Data: msg.Data()},
				msg:    msg,
			})
		}
	}
}
