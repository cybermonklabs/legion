package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

func (c *Client) PublishTakesJetStream(ctx context.Context, topic string) bool {
	jetStream := c.publishTakesJetStream(ctx, topic)
	if c != nil && c.afterPublishTransport != nil {
		c.afterPublishTransport(topic, jetStream)
	}
	return jetStream
}

func (c *Client) publishTakesJetStream(ctx context.Context, topic string) bool {
	if !c.UsesCoreTransport(topic) {
		return true
	}
	if c == nil || subjectsCapture(roleLaneSubjects, topic) {
		return false
	}
	c.rereadForTransport(ctx)
	return c.DeployedStreamCaptures(topic)
}

func (c *Client) rereadForTransport(ctx context.Context) {
	if c.subjectsRefused.Load() {
		return
	}
	c.subjectsRereadMu.Lock()
	reading := c.subjectsRereading
	switch {
	case reading != nil && c.rereadClock().Now().Sub(c.subjectsRereadStarted) < c.subjectsRereadWait():
		c.subjectsRereadMu.Unlock()
		return
	case reading == nil:
		conn := c.ConnectedConn()
		if conn == nil || c.rereadClock().Now().Sub(c.subjectsRereadAt) < streamSubjectsRereadGap {
			c.subjectsRereadMu.Unlock()
			return
		}
		reading, _ = c.startRereadLocked(conn)
	}
	c.subjectsRereadMu.Unlock()
	select {
	case <-reading:
	case <-ctx.Done():
	}
}

func (c *Client) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	ack, err := c.PublishAckWithin(ctx, item)
	if err != nil {
		return err
	}
	if published != nil {
		published(item.Topic, ack.Duplicate, ack.Resent)
	}
	return nil
}

func (c *Client) MaxPayload(ctx context.Context) (int64, bool) {
	limit, answered := readPayloadLimit(ctx, c.Connection())
	return limit, answered && limit > 0
}

const sessionOnlyHeader = "Envoy-Session-Only"

func (c *Client) PublishSessionOnlyAck(ctx context.Context, item contracts.Envelope, byKey bool) (StoredAck, error) {
	var msgID string
	if byKey {
		msgID = KeyedMsgID(item, item.Topic)
	}
	return c.publishAckOnAs(ctx, item, true, nats.Header{sessionOnlyHeader: {"1"}}, msgID)
}

func (c *Client) PublishAckWithin(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.PublishAckWithinKeptFor(ctx, item, Keep{})
}

func (c *Client) PublishAckWithinKeptFor(ctx context.Context, item contracts.Envelope, keep Keep) (StoredAck, error) {
	return c.publishAckOn(ctx, item, c.PublishTakesJetStream(ctx, item.Topic), keep.header())
}

func (c *Client) PublishAckOn(ctx context.Context, item contracts.Envelope, jetStream bool) (StoredAck, error) {
	return c.publishAckOn(ctx, item, jetStream, nil)
}

func (c *Client) PublishAckByKeyWithinKeptFor(ctx context.Context, item contracts.Envelope, keep Keep) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item, c.PublishTakesJetStream(ctx, item.Topic), keep.header(), KeyedMsgID(item, item.Topic))
}

func (c *Client) PublishAckByKeyOn(ctx context.Context, item contracts.Envelope, jetStream bool) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item, jetStream, nil, KeyedMsgID(item, item.Topic))
}

func (c *Client) publishAckOn(ctx context.Context, item contracts.Envelope, jetStream bool, header nats.Header) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item, jetStream, header, "")
}

func (c *Client) publishAckOnAs(ctx context.Context, item contracts.Envelope, jetStream bool, header nats.Header, msgID string) (StoredAck, error) {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), item.Topic) {
		return StoredAck{}, subjectNotDeployed(item.Topic)
	}
	if !jetStream {
		return StoredAck{}, c.PublishCoreContext(ctx, item.Topic, item)
	}
	return c.publishJetStream(ctx, item, header, msgID)
}
