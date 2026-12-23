package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (c *Client) checkSend(msg *nats.Msg) error {
	return payloadTooLarge(int64(MessageBytes(msg)), c.payloadLimit())
}

func (c *Client) payloadLimit() int64 {
	limit, answered := readPayloadLimit(context.Background(), c.Connection())
	if !answered {
		limit = c.maxPayload.Load()
	}
	if c.maxPayloadCap > 0 && limit > c.maxPayloadCap {
		return c.maxPayloadCap
	}
	return limit
}

// PayloadLimit is the max payload every send of the client is held to (payloadLimit): the
// installed connection's own answer, read within ConnLockWait, the last limit that connection
// reported where the read does not answer, and 0 before the first connection.
func (c *Client) PayloadLimit() int64 { return c.payloadLimit() }

// WithMaxPayloadCap holds every size check of the client (payloadLimit) to n bytes wherever the
// installed connection answers a larger max payload, as a connection to a server whose
// max_payload is n would be held. It is for tests alone, which need one connection of their
// package's shared server held to a smaller max payload than the server's, and not a server of
// their own: cmd/listener's relay row whose relay connection cannot fit even a bare notice, and
// internal/ghrename's row of a copy in the band. No deployment sets it, and no caller outside a
// test may. nats.go still holds a send to the server's own max payload.
func WithMaxPayloadCap(n int64) ConnectOption {
	return clientOption(func(o *connectOpts) { o.maxPayloadCap = n })
}

func readPayloadLimit(ctx context.Context, conn *nats.Conn) (int64, bool) {
	if conn == nil {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, ConnLockWait)
	defer cancel()
	return readWithin(ctx, conn.MaxPayload)
}

// TooLargeToPublish answers the ErrTooLarge a publish of item on its own topic (PublishAckWithin)
// would meet, and nil for a message that publish takes or while the client knows no max payload.
// A topic the stream stores holds the envelope to ownTopicTooLarge's two bounds, the rule
// publishJetStream holds the same envelope to; any other topic holds it to the max payload alone,
// as its core publish does (PublishCoreContext). It sends nothing; its limit read is bounded
// (payloadLimit), so a caller asks it before any other bus work for the message. The envelope is
// measured rather than kept (encodedBytes).
//
// A caller may add fields to the envelope before it publishes (cmd/listener's sender stamp), and a
// forward of it carries another dedupe key and header (StartRequestStoredTo), so nil does not
// promise every later send of the message fits: the publish makes its own check
// (publishJetStream), a forward its own of the stream's bound alone (checkSend), and a caller
// whose sender still waits for a forward asks RelayFrameTooLarge of it first.
func (c *Client) TooLargeToPublish(item contracts.Envelope) error {
	return c.tooLargeUnder(item, StoredMsgID(item))
}

// TooLargeToPublishByKey is TooLargeToPublish for an envelope published under the message id of
// its own dedupe key (PublishAckByKeyWithinKeptFor, PublishAckByKeyOn), which it measures in place
// of StoredMsgID's: for a key of the caller's own form that id is longer than the event id
// StoredMsgID would give it, so the shorter measure would let an envelope within that difference
// of the bound reach the send's own refusal after the route charged it.
func (c *Client) TooLargeToPublishByKey(item contracts.Envelope) error {
	return c.tooLargeUnder(item, ForwardMsgID(item.DedupeKey, item.Topic))
}

func (c *Client) tooLargeUnder(item contracts.Envelope, msgID string) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	if c.publishPathOf(item.Topic) != overJetStream {
		return payloadTooLarge(size, maxPayload)
	}
	return ownTopicTooLarge(size, msgIDHeader(msgID), item.Topic, maxPayload)
}

// TooLargeToStore checks an envelope's physical bytes with its intended message id, without a
// relay reserve. A marked route may keep or hand off the message instead of storing it for its
// requested target. An empty msgID checks the envelope alone until its destination is known;
// the actual publish checks every effective header, including keep metadata.
func (c *Client) TooLargeToStore(item contracts.Envelope, msgID string) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	header := msgIDHeader(msgID)
	return payloadTooLarge(size+int64(MessageBytes(&nats.Msg{Header: header})), maxPayload)
}

// RelayFrameTooLarge holds a waiting sender's actual forward to both bounds, physical first: the
// envelope under the headers its forward is stored with (forwardHeader, which startStoredForward
// sends), then its relay frame, which carries only the relay's headers, never the stored copy's
// message-id or keep headers.
func (c *Client) RelayFrameTooLarge(subject string, item contracts.Envelope, msgID string, keep Keep) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	return ownTopicTooLarge(size, forwardHeader(msgID, keep), subject, maxPayload)
}

func (c *Client) measured(item contracts.Envelope) (size, maxPayload int64, ok bool) {
	maxPayload = c.payloadLimit()
	if maxPayload <= 0 {
		return 0, 0, false
	}
	size, ok = encodedBytes(item)
	return size, maxPayload, ok
}

func ownTopicTooLarge(size int64, header nats.Header, topic string, maxPayload int64) error {
	if err := payloadTooLarge(size+int64(MessageBytes(&nats.Msg{Header: header})), maxPayload); err != nil {
		return err
	}
	return relayFrameTooLarge(size, topic, maxPayload)
}

func relayFrameTooLarge(data int64, subject string, maxPayload int64) error {
	frame := data + int64(RelayFrameHeaderBytes(subject))
	if maxPayload <= 0 || frame <= maxPayload {
		return nil
	}
	return &MessageTooLargeError{Size: frame, Data: data, MaxPayload: maxPayload}
}

func encodedBytes(item contracts.Envelope) (int64, bool) {
	var encoded byteCount
	if err := json.NewEncoder(&encoded).Encode(item); err != nil {
		return 0, false
	}
	return int64(encoded) - 1, true
}

func (c *Client) refused(err error, msg *nats.Msg) error {
	if errors.Is(err, nats.ErrMaxPayload) {
		return pastMaxPayload(int64(MessageBytes(msg)), c.maxPayload.Load())
	}
	return Reconnecting(err)
}

func payloadTooLarge(size, maxPayload int64) error {
	if maxPayload <= 0 || size <= maxPayload {
		return nil
	}
	return pastMaxPayload(size, maxPayload)
}

func pastMaxPayload(size, maxPayload int64) error {
	return &MessageTooLargeError{Size: size, MaxPayload: maxPayload}
}

// MessageTooLargeError is the ErrTooLarge of a message past the server's max payload, with the
// numbers the refusal was made on: the type every refusal of this package for a message past the
// max payload takes, in one of two wordings. A subject past what NATS takes is ErrTooLarge too, but
// not this type (checkSubject), and neither is a key-value bucket's refusal (kv.go).
//
// Size is the bytes held against MaxPayload: the message's data and headers as nats.go counts them
// (MessageBytes), or, for the refusal of a message stored with less room than its relay frame needs
// (relayFrameTooLarge), that frame, the data and the relay's headers (RelayFrameHeaderBytes).
// MaxPayload is the max payload the message was held to: the one the client last read for its own
// checks, or the connection's own for nats.go's (refused). Data is the message's own bytes in
// relayFrameTooLarge's refusal, whose wording names both, and 0 in every other. A caller that must
// name those numbers, as cmd/listener's relay does in the notice of a frame it could not publish,
// reads them from the refusal rather than from the client again, which a reconnect may have moved
// since.
type MessageTooLargeError struct {
	Size, Data, MaxPayload int64
}

func (e *MessageTooLargeError) Error() string {
	if e.Data > 0 {
		return fmt.Sprintf("%s: a message of %d bytes, which reaches a session in a relay frame of %d bytes with the relay's headers, against the server's max payload of %d bytes",
			ErrTooLarge, e.Data, e.Size, e.MaxPayload)
	}
	return fmt.Sprintf("%s: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, e.Size, e.MaxPayload)
}

// Unwrap is ErrTooLarge, so errors.Is reads the refusal as ErrTooLarge and as ErrRefused.
func (e *MessageTooLargeError) Unwrap() error { return ErrTooLarge }

// MessageBytes is what nats.go holds msg to against the server's max payload: its data and its
// headers as nats.go encodes them (nats.go v1.55.0 Conn.publish counts len(data)+len(hdr)), which
// nats.Msg.Size counts with the subject and the reply, which the max payload leaves out. It is the
// one count of a message's size: every check here makes it, and so does a caller outside the
// package that measures a frame (cmd/listener's tests).
func MessageBytes(msg *nats.Msg) int {
	return msg.Size() - len(msg.Subject) - len(msg.Reply)
}

func msgIDHeader(msgID string) nats.Header {
	if msgID == "" {
		return nil
	}
	return nats.Header{nats.MsgIdHdr: []string{msgID}}
}

func forwardHeader(msgID string, keep Keep) nats.Header {
	header := keep.header()
	if header == nil {
		return msgIDHeader(msgID)
	}
	if msgID != "" {
		header.Set(nats.MsgIdHdr, msgID)
	}
	return header
}

func withMsgID(header nats.Header, msgID string) nats.Header {
	if msgID == "" {
		return header
	}
	if header == nil {
		return msgIDHeader(msgID)
	}
	header = maps.Clone(header)
	header.Set(nats.MsgIdHdr, msgID)
	return header
}

type byteCount int64

func (n *byteCount) Write(p []byte) (int, error) {
	*n += byteCount(len(p))
	return len(p), nil
}
