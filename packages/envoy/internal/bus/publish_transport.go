// The publish transport: its judgement of a publish's transport (PublishTakesJetStream) and the
// publishes on that answer (PublishAckWithin, PublishAckWithinKeptFor, PublishEachWithin, PublishAckOn).

package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

// PublishTakesJetStream reports whether a publish of topic takes JetStream rather than core NATS:
// the judgement PublishReportingDuplicateWithin makes of its transport, for a caller that decides
// something else of the publish by it too and then publishes on that one answer (PublishAckOn). A
// topic the subjects the client holds leave core (UsesCoreTransport) takes JetStream once a read
// of the subjects again captures it (rereadForTransport), and keeps core NATS on the subjects the
// client holds wherever that read is not made: inside streamSubjectsRereadGap of the last such
// read's end, while a read of them is in flight and younger than subjectsRereadWait,
// on a client with no connection or whose NATS user may not read the stream,
// and when the read fails or ctx ends first. A role lane and its exception lane read nothing and
// keep core NATS. A topic this build stores takes JetStream whatever the subjects the client holds
// say, with no read here: it never takes core NATS, and PublishAckOn refuses it only on a read of
// its own (publishPathOf, undeployedOnFreshRead).
//
// It is not a refusal: a core publish of a topic the stream captures is stored too, under no
// MsgId and with no acknowledgement, so it waits out neither the gap nor a read in flight
// younger than subjectsRereadWait, where a fresh judgement waits for both
// (SubjectsAsk.Uncaptured). A core publish of a topic no stream captures - a
// delivery exception on a github, dispatch, slack or legion lane, an ad-hoc topic - would
// otherwise wait out a read the server leaves unanswered, as during a JetStream leader change.
// Taking JetStream for such a topic on no read would wait out the publish's whole deadline
// for an acknowledgement no stream sends. A read in flight at least subjectsRereadWait old
// is joined until it ends or ctx does. Once it ends, the next judgement past
// streamSubjectsRereadGap starts a read of its own.
// So a direct publish in the roll window inside the gap or during an unanswered read goes over core
// NATS, stored, with no MsgId and no acknowledgement.
func (c *Client) PublishTakesJetStream(ctx context.Context, topic string) bool {
	jetStream := c.publishTakesJetStream(ctx, topic)
	if c != nil && c.afterPublishTransport != nil {
		c.afterPublishTransport(topic, jetStream)
	}
	return jetStream
}

// publishTakesJetStream is PublishTakesJetStream's decision, before its test hook
// (WithAfterPublishTransport) is told of it.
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

// rereadForTransport is a publish transport's read of the deployed subjects again
// (PublishTakesJetStream): it starts one on the connection the client is connected over unless
// the last ended within streamSubjectsRereadGap. It joins a read in flight once subjectsRereadWait
// has passed since subjectsRereadStarted. That age includes the connection-lock wait, before the
// read's own bound starts (startRereadLocked). It waits for the read it starts or joins to end or
// for ctx to. It reads nothing on a client whose NATS user may not read the stream
// (subjectsRefused).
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

// PublishEachWithin publishes item on its own topic as PublishAckWithin does, and once the
// publish succeeds calls published, when it is not nil, with that topic and the stream's
// acknowledgement: its duplicate verdict, and whether the verdict answers a resend
// (StoredAck.Resent), which can make a duplicate this call's own first copy. It is the webhook
// handlers' publisher (webhook.Publisher), which a publisher that also puts copies on other
// topics implements by calling published once for each topic it published on
// (ghrename.Publisher).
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

// MaxPayload is the max payload the server c is connected to advertises, read within ctx, and
// whether the read answered with a limit (advertisedMaxPayload): false without a connection, for a
// read that did not answer and for a limit of 0 or less. The GitHub webhook route weighs an
// envelope that carries GitHub's body against it before the publish (webhook.Publisher).
func (c *Client) MaxPayload(ctx context.Context) (int64, bool) {
	return advertisedMaxPayload(ctx, c.Connection())
}

// PublishAckWithin publishes item on its own topic as PublishReportingDuplicateWithin does, over
// the same two transports and bounded as PublishWithin is, by the earlier of ctx's own deadline and
// publishBound on either path, and returns the stream's whole acknowledgement rather than its
// duplicate verdict alone: the sequence, the verdict, and whether the verdict answers a resend
// (StoredAck.Resent), which can make a duplicate this call's own first copy. A core-transport topic
// has no acknowledgement, so it answers the zero StoredAck beside PublishCoreContext's error. The
// listener's send route publishes through PublishAckWithinKeptFor, this publish with the keep
// headers: its sender limit charges nothing for a copy the stream already held, and one for a
// copy this call may have stored (cmd/listener's senderCharge.published). It judges the transport
// (PublishTakesJetStream) and then publishes on it (publishAckOn, through
// PublishAckWithinKeptFor).
//
// The path is publishPathOf's, shared by the other publish functions. A
// topic this build stores goes through JetStream while the deployed stream captures it and is
// never sent over core NATS: while the deployed stream does not capture it, as a read of its
// subjects that started after this call confirms, this returns the zero StoredAck and an error
// wrapping ErrSubjectNotDeployed before anything is sent, so no core subscriber is handed a copy
// the stream does not hold and no sender is answered as if it were stored (publishAckOn, through
// PublishAckWithinKeptFor).
func (c *Client) PublishAckWithin(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.PublishAckWithinKeptFor(ctx, item, Keep{})
}

// PublishAckWithinKeptFor publishes on item's own topic like PublishAckWithin. On the stored
// path a positive keep time writes both keep headers from keep.
func (c *Client) PublishAckWithinKeptFor(ctx context.Context, item contracts.Envelope, keep Keep) (StoredAck, error) {
	return c.publishAckOn(ctx, item, c.PublishTakesJetStream(ctx, item.Topic), keep.header())
}

// PublishAckOn publishes item on its own topic as PublishAckWithin does, bounded as it is, on
// the transport its caller decided rather than one it judges itself: JetStream when jetStream,
// answering the stream's whole acknowledgement, and core NATS otherwise (PublishCoreContext),
// answering the zero StoredAck. It is for a caller that decides something else of the publish by
// the same judgement (PublishTakesJetStream), so the two cannot read the deployed subjects apart:
// the listener's publish route counts the message's recipients by the answer it publishes on
// (cmd/listener's recipientCounts), and charges the sender as the send route does.
//
// It reads the subjects for one case alone, before it sends anything: a topic this build stores
// that the subjects the client holds leave uncaptured, which PublishTakesJetStream answers
// JetStream for. That publish is refused with ErrSubjectNotDeployed once a read of the subjects
// that started after this call leaves the topic uncaptured too, and goes through JetStream
// otherwise, the read that captures it and the read that could not be made alike
// (undeployedOnFreshRead): the subjects the client holds can be a minute old, and a refusal on
// them alone would reject, during a roll, a message the newer build's stream stores.
func (c *Client) PublishAckOn(ctx context.Context, item contracts.Envelope, jetStream bool) (StoredAck, error) {
	return c.publishAckOn(ctx, item, jetStream, nil)
}

// PublishAckByKeyWithinKeptFor publishes like PublishAckWithinKeptFor, under the message id of
// item's own dedupe key on its topic (ForwardMsgID), whatever that key's form. A caller that named
// the key promises one message under it, so every repeat of it inside the stream's duplicate window
// is stored once and answered as a duplicate of the first copy; under envelopeMsgID's rule only a
// key that names its event earns that. The listener's send route publishes a send that names its
// idempotency_key through it.
func (c *Client) PublishAckByKeyWithinKeptFor(ctx context.Context, item contracts.Envelope, keep Keep) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item, c.PublishTakesJetStream(ctx, item.Topic), keep.header(), ForwardMsgID(item.DedupeKey, item.Topic))
}

// PublishAckByKeyOn publishes like PublishAckOn, under the message id of item's own dedupe key as
// PublishAckByKeyWithinKeptFor does. The listener's publish route publishes a publish that names its
// idempotency_key through it.
func (c *Client) PublishAckByKeyOn(ctx context.Context, item contracts.Envelope, jetStream bool) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item, jetStream, nil, ForwardMsgID(item.DedupeKey, item.Topic))
}

// publishAckOn publishes on the caller's chosen transport without judging it again, with header
// on the stored path, under the envelope's own message id (envelopeMsgID).
func (c *Client) publishAckOn(ctx context.Context, item contracts.Envelope, jetStream bool, header nats.Header) (StoredAck, error) {
	return c.publishAckOnAs(ctx, item, jetStream, header, "")
}

// publishAckOnAs is publishAckOn under msgID on the stored path, and under the envelope's own
// message id where msgID is empty.
func (c *Client) publishAckOnAs(ctx context.Context, item contracts.Envelope, jetStream bool, header nats.Header, msgID string) (StoredAck, error) {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), item.Topic) {
		return StoredAck{}, subjectNotDeployed(item.Topic)
	}
	if !jetStream {
		return StoredAck{}, c.PublishCoreContext(ctx, item.Topic, item)
	}
	if msgID == "" {
		return c.publishJetStream(ctx, item, header)
	}
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	return c.publishStoredEnvelope(ctx, item.Topic, item, msgID, header)
}
