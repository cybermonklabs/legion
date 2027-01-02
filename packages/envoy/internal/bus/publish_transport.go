package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// CapturesNow reads the stream's current subjects before a writer chooses an optional stored lane.
// It does not use the transport cache: a removed lane must never turn a stored notice into core NATS.
func (c *Client) CapturesNow(ctx context.Context, subject string) (bool, error) {
	info, err := RequestOnConnection(ctx, c, func(bound context.Context) (*nats.StreamInfo, error) {
		return c.JS().StreamInfo(Stream, nats.Context(bound))
	})
	eventline.APIError("Client.CapturesNow", "STREAM.INFO", err)
	if err != nil {
		return false, err
	}
	return subjectsCapture(info.Config.Subjects, subject), nil
}

func (c *Client) PublishTakesJetStream(ctx context.Context, topic string) bool {
	jetStream := c.publishTakesJetStream(ctx, topic)
	c.afterPublishTransportForTest(topic, jetStream)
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

// PublishHeldWithin publishes item as PublishEachWithin does and answers the envelope the stream
// holds for it on its subject: item where the stream stored it, and, where the stream already held a
// message of item's id (a duplicate), the envelope stored at the sequence the duplicate verdict
// names, which carries the event id, trace id and issue time of the publish that stored it. It reads
// that sequence alone, as StoredMessageAt does. A message that left the stream, one the server
// cannot read, one on another subject and one of another dedupe key each answer an error.
func (c *Client) PublishHeldWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error) {
	ack, err := c.PublishAckWithin(ctx, item)
	if err != nil {
		return contracts.Envelope{}, err
	}
	if published != nil {
		published(item.Topic, ack.Duplicate, ack.Resent)
	}
	if !ack.Duplicate {
		return item, nil
	}
	return c.storedEnvelopeAt(ctx, item, ack.Sequence)
}

func (c *Client) storedEnvelopeAt(ctx context.Context, item contracts.Envelope, seq uint64) (contracts.Envelope, error) {
	if seq == 0 {
		return contracts.Envelope{}, fmt.Errorf("the stream's duplicate verdict on %s named no sequence", item.Topic)
	}
	stored, err := c.StoredMessageAt(ctx, item.Topic, seq)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("read sequence %d of %s: %w", seq, item.Topic, err)
	}
	if stored.Subject != item.Topic {
		return contracts.Envelope{}, fmt.Errorf("the stream holds a message on %s at sequence %d, not one on %s", stored.Subject, seq, item.Topic)
	}
	held, err := roleframe.DecodeEnvelope(stored.Data)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("decode sequence %d of %s: %w", seq, item.Topic, err)
	}
	if held.DedupeKey != item.DedupeKey {
		return contracts.Envelope{}, fmt.Errorf("sequence %d of %s holds dedupe key %q, not %q", seq, item.Topic, held.DedupeKey, item.DedupeKey)
	}
	return held, nil
}

// HoldsWithin reports whether the stream holds item on its subject, by item's message id
// (StoredMsgID), among the messages stored there from since through until. It reads those messages
// one at a time, oldest first, and stops at the first of item's id, at the first stored after
// until, or at the subject's end; it sends nothing, and reads nothing stored before since.
func (c *Client) HoldsWithin(ctx context.Context, item contracts.Envelope, since, until time.Time) (bool, error) {
	msgID := StoredMsgID(item)
	if msgID == "" {
		return false, fmt.Errorf("an envelope on %s has no message id to find", item.Topic)
	}
	stored, err := c.FirstStoredMessageSince(ctx, item.Topic, since)
	for ; err == nil; stored, err = c.NextStoredMessage(ctx, item.Topic, stored.Sequence+1) {
		if stored.Time.After(until) {
			return false, nil
		}
		if stored.Subject != item.Topic || stored.MsgID != msgID && !KeyedMessageID(stored.MsgID) {
			continue
		}
		if held, err := roleframe.DecodeEnvelope(stored.Data); err == nil &&
			held.EventID == item.EventID && held.Source == item.Source && held.SourceEventID == item.SourceEventID &&
			held.Topic == item.Topic && held.DedupeKey == item.DedupeKey {
			return true, nil
		}
	}
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	return false, fmt.Errorf("read %s from %s: %w", item.Topic, since.UTC().Format(time.RFC3339Nano), err)
}

func (c *Client) MaxPayload(ctx context.Context) (int64, bool) {
	limit, answered := readPayloadLimit(ctx, c.Connection())
	return limit, answered && limit > 0
}

func (c *Client) PublishAckWithin(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.PublishAckOn(ctx, item, StoredMsgID(item), c.PublishTakesJetStream(ctx, item.Topic))
}

// PublishAckOn publishes item under msgID on the selected transport.
func (c *Client) PublishAckOn(ctx context.Context, item contracts.Envelope, msgID string, jetStream bool) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item.Topic, item, jetStream, nil, msgID)
}

// PublishAckAsKeptFor publishes item on subject under msgID, whatever subject item's topic names:
// through the stream where the stream stores subject, with keep's headers, and on core NATS
// elsewhere. A publisher that moves to another subject keeps msgID, so the stream stores one copy of
// a message sent on both. It refuses a copy of Dispatch's, or one marked with a role, that
// FirstCopyTooLarge would.
func (c *Client) PublishAckAsKeptFor(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (StoredAck, error) {
	if needsOriginRoom(item) {
		if err := c.FirstCopyTooLarge(item, msgID, keep); err != nil {
			return StoredAck{}, err
		}
	}
	return c.publishAckOnAs(ctx, subject, item, c.PublishTakesJetStream(ctx, subject), keep.header(), msgID)
}

// PublishFencedAsKeptFor is PublishAckAsKeptFor under fence: the stream stores the copy only while
// fence.Sequence is the last marker of its role, and answers ErrHolderMoved otherwise.
func (c *Client) PublishFencedAsKeptFor(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep, fence HolderFence) (StoredAck, error) {
	if needsOriginRoom(item) {
		if err := c.FirstCopyTooLarge(item, msgID, keep); err != nil {
			return StoredAck{}, err
		}
	}
	ack, err := c.publishAckOnAs(ctx, subject, item, c.PublishTakesJetStream(ctx, subject), fence.set(keep.header()), msgID)
	return ack, holderMoved(err)
}

func (c *Client) publishAckOnAs(ctx context.Context, subject string, item contracts.Envelope, jetStream bool, header nats.Header, msgID string) (StoredAck, error) {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	if !jetStream {
		return StoredAck{}, c.PublishCoreContext(ctx, subject, item)
	}
	return c.publishJetStream(ctx, subject, item, header, msgID)
}
