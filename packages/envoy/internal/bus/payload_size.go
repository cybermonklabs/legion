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

func (c *Client) PayloadLimit() int64 { return c.payloadLimit() }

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

func (c *Client) TooLargeToPublish(item contracts.Envelope) error {
	return c.tooLargeUnder(item, StoredMsgID(item))
}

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

func (c *Client) TooLargeToStore(item contracts.Envelope, msgID string) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	header := msgIDHeader(msgID)
	return payloadTooLarge(size+int64(MessageBytes(&nats.Msg{Header: header})), maxPayload)
}

// RelayFrameTooLarge answers whether a forward of item to subject under msgID and keep is past the
// max payload. A forward that a bound refuses even without its Envoy-Origin-Subject header, the
// store with its headers first and then the relay frame, gets that bound's refusal, as a forward
// without the header would; only a forward that the header alone takes past the max gets
// *CopyTooLargeError naming it.
func (c *Client) RelayFrameTooLarge(subject string, item contracts.Envelope, msgID string, keep Keep) error {
	sizes, ok := copySizesOf(item, msgID, keep)
	maxPayload := c.payloadLimit()
	if !ok || maxPayload <= 0 {
		return nil
	}
	if err := payloadTooLarge(sizes.withoutOrigin, maxPayload); err != nil {
		return err
	}
	origin := subject
	if keep.Origin != "" && originHeaderTrusted(subject) {
		origin = keep.Origin
	}
	if err := relayFrameTooLarge(sizes.data, subject, origin, maxPayload); err != nil {
		return err
	}
	return sizes.past(maxPayload)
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
	return relayFrameTooLarge(size, topic, topic, maxPayload)
}

func relayFrameTooLarge(data int64, subject, origin string, maxPayload int64) error {
	frame := data + int64(RelayFrameHeaderBytesOf(RelayFrameSubjects(subject, origin)))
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

func (e *MessageTooLargeError) Unwrap() error { return ErrTooLarge }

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
