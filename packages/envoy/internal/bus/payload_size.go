// What NATS takes whole: the one size rule every send of this client holds its message to, the
// headers it counts, the room a stored message's relay frame needs beside them, and the one refusal
// a message past the server's max payload earns. The rest of the package's refusals keep files of
// their own the same way (confirm.go, denials.go).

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

// checkSend is the size check every send of the client makes of msg before it waits on a
// reconnect, reads its context or deadline, or sends anything: the ErrTooLarge of a message whose
// data and headers (MessageBytes) are past the installed connection's limit, and nil otherwise.
// nats.go refuses such a message before sending it (nats.ErrMaxPayload, which refused
// names), but a JetStream publish reads its context first (nats.go v1.55.0 requestWithContext), a
// core one is refused on an ended context first (publishConfirmed), and a wait for a reconnect
// comes before either, so a caller whose time had run out read the refusal as a bus that did not
// answer, though the bus was never asked. The sends that make it are every one a caller's payload
// reaches: stored envelope and raw writes, core publishes, stored forwards, window sends and relay
// frames. publishJetStream shares the physical rule through ownTopicTooLarge. A publish window
// reads its deadline before this check and again after it (window.checkSend). payloadLimit bounds
// the fresh read and falls back only when the installed connection cannot answer.
func (c *Client) checkSend(msg *nats.Msg) error {
	return payloadTooLarge(int64(MessageBytes(msg)), c.payloadLimit())
}

// payloadLimit uses the installed connection, not ConnectedConn: the callback-maintained
// connected flag can lag a connection nats.go has already reconnected. An answered limit,
// including zero, supersedes the cache. Only an unanswered read uses the last limit the installed
// connection reported. No read or formatter holds a client lock while waiting on nats.go. A
// client given WithMaxPayloadCap holds either limit, the answered one or the last reported, to
// the cap where it is larger; a limit of zero, which knows no max payload, stays zero.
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

// readPayloadLimit bounds even a live caller's read by ConnLockWait. readWithin also lets a
// free connection answer an ended ctx. No connection or unanswered read invents a limit.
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

// tooLargeUnder is TooLargeToPublish's check of item published under msgID.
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

// measured is item's size as a send encodes it (encodedBytes) and the max payload the client last
// read, the two numbers TooLargeToPublish and RelayFrameTooLarge hold a message to, and false when
// there is nothing to hold it to: the client knows no max payload, which it reads as 0, or the
// envelope does not encode. The max payload is read first, so a client that knows none encodes
// nothing.
func (c *Client) measured(item contracts.Envelope) (size, maxPayload int64, ok bool) {
	maxPayload = c.payloadLimit()
	if maxPayload <= 0 {
		return 0, 0, false
	}
	size, ok = encodedBytes(item)
	return size, maxPayload, ok
}

// ownTopicTooLarge is the rule a publish of an envelope of size bytes on topic, a topic the stream
// stores, under header, is held to: the stream's bound first,
// the envelope and header within maxPayload, which is checkSend's rule, so a message past the max
// payload by itself is named as such; then the relay frame's, the envelope and the relay's headers
// within it too (relayFrameTooLarge), since the relay hands a session the stored envelope under
// headers of its own and none of the stored message's. TooLargeToPublish asks it of an envelope it
// measured and publishJetStream of the bytes it sends, so the route's check and the publish cannot
// hold one envelope to two rules.
func ownTopicTooLarge(size int64, header nats.Header, topic string, maxPayload int64) error {
	if err := payloadTooLarge(size+int64(MessageBytes(&nats.Msg{Header: header})), maxPayload); err != nil {
		return err
	}
	return relayFrameTooLarge(size, topic, maxPayload)
}

// relayFrameTooLarge is the ErrTooLarge of a message of data bytes stored on subject whose relay
// frame, its data and the relay's headers (RelayFrameHeaderBytes), is past maxPayload, and nil for
// one within it or for a maxPayload of 0, which a client that knows no max payload reads. The
// refusal's Size is the frame, the bytes held against maxPayload, and its Data the message's own.
func relayFrameTooLarge(data int64, subject string, maxPayload int64) error {
	frame := data + int64(RelayFrameHeaderBytes(subject))
	if maxPayload <= 0 || frame <= maxPayload {
		return nil
	}
	return &MessageTooLargeError{Size: frame, Data: data, MaxPayload: maxPayload}
}

// encodedBytes is the size of item as a send encodes it (json.Marshal), counted rather than kept,
// and false for an envelope that does not encode: an expects_reply outside its vocabulary
// (listenerwire.ExpectsReply.MarshalJSON), which no route builds. Such an envelope has no size to
// hold to a bound, so a check answers nil for it, and the send it checked fails on the same
// encoding and returns that encoding's error as it is.
func encodedBytes(item contracts.Envelope) (int64, bool) {
	var encoded byteCount
	if err := json.NewEncoder(&encoded).Encode(item); err != nil {
		return 0, false
	}
	// Encode ends what it writes with a newline, which json.Marshal, and so the send, leaves out.
	return int64(encoded) - 1, true
}

// refused formats a refusal nats.go already made. It never asks the connection for state: a
// reconnect or stalled write may hold nats.go's lock. Its ErrTooLarge names msg's size
// (MessageBytes), the data and headers nats.go refused: a caller hands it the message it sent,
// and sendStored hands it its caller's message, whose data and headers the send's own copy
// carries unchanged. Other errors keep their reconnect classification.
func (c *Client) refused(err error, msg *nats.Msg) error {
	if errors.Is(err, nats.ErrMaxPayload) {
		return pastMaxPayload(int64(MessageBytes(msg)), c.maxPayload.Load())
	}
	return Reconnecting(err)
}

// payloadTooLarge is the ErrTooLarge of a message of size bytes, headers included, past
// maxPayload, and nil for one within it or for a maxPayload of 0, which a client whose first
// connection has not connected reads.
func payloadTooLarge(size, maxPayload int64) error {
	if maxPayload <= 0 || size <= maxPayload {
		return nil
	}
	return pastMaxPayload(size, maxPayload)
}

// pastMaxPayload is the ErrTooLarge of a message of size bytes, headers included, past the server's
// max payload: payloadTooLarge's before a send and refused's after nats.go's, so a caller reads one
// answer whichever made it.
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

// msgIDHeader is the Nats-Msg-Id header, or none for an empty id.
func msgIDHeader(msgID string) nats.Header {
	if msgID == "" {
		return nil
	}
	return nats.Header{nats.MsgIdHdr: []string{msgID}}
}

// forwardHeader is the header a forward is stored under (startStoredForward) and a waiting
// sender's check counts (RelayFrameTooLarge): keep's headers (Keep.header) with the Nats-Msg-Id
// msgID, or that id alone for a default keep; an empty msgID adds none. It sets the id in the map
// Keep.header made, so it copies no header.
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

// withMsgID adds the effective message id without changing a caller-owned header map.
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

// byteCount is an io.Writer that counts the bytes written to it and keeps none of them.
type byteCount int64

func (n *byteCount) Write(p []byte) (int, error) {
	*n += byteCount(len(p))
	return len(p), nil
}
