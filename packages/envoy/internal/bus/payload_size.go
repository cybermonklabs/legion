package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (c *Client) checkSend(msg *nats.Msg) error {
	return payloadTooLarge(int64(MessageBytes(msg)), c.payloadLimit())
}

func windowSendTooLarge(msg *nats.Msg, laterCopy bool, limit int64) error {
	room := int64(0)
	if !laterCopy && leavesOriginRoom(msg.Subject) {
		room = native.OriginHeaderRoomBytes
	}
	return tooLargeLeaving(room, int64(MessageBytes(msg)), limit)
}

func leavesOriginRoom(subject string) bool {
	_, perSession := contracts.PerSessionFormOf(subject)
	return perSession || strings.HasPrefix(subject, contracts.AgentTopicPrefix) || strings.HasPrefix(subject, KeptRoleSubjectPrefix)
}

func (c *Client) payloadLimit() int64 {
	limit, _ := c.payloadLimitOf(c.Connection())
	return limit
}

func (c *Client) payloadLimitOf(conn *nats.Conn) (limit int64, answered bool) {
	limit, answered = readPayloadLimit(context.Background(), conn)
	if !answered {
		limit = c.maxPayload.Load()
	}
	if c.maxPayloadCap > 0 && limit > c.maxPayloadCap {
		limit = c.maxPayloadCap
	}
	return limit, answered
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
	return c.TooLargeToPublishAs(item, StoredMsgID(item))
}

// TooLargeToPublishAs refuses item where its own publish on its topic, stored under msgID, would be too large.
func (c *Client) TooLargeToPublishAs(item contracts.Envelope, msgID string) error {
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

// SessionCopyTooLarge refuses a copy of item, stored under msgID, that leaves less than
// native.OriginHeaderRoomBytes free under the server's max payload: the size check of a publisher's copy
// for one session or for a role.
func (c *Client) SessionCopyTooLarge(item contracts.Envelope, msgID string) error {
	return c.sessionCopyTooLarge(item, msgIDHeader(msgID))
}

func (c *Client) sessionCopyTooLarge(item contracts.Envelope, header nats.Header) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	return tooLargeLeaving(native.OriginHeaderRoomBytes, size+int64(MessageBytes(&nats.Msg{Header: header})), maxPayload)
}

func (c *Client) RelayFrameTooLarge(subject string, item contracts.Envelope, msgID string, keep Keep) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	if _, _, err := fitHeader(size, forwardHeader(msgID, keep), item, maxPayload); err != nil {
		return err
	}
	return relayFrameTooLarge(size, subject, maxPayload)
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
	if err := json.NewEncoder(&encoded).Encode(item.ForBroker()); err != nil {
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
	return tooLargeLeaving(0, size, maxPayload)
}

func tooLargeLeaving(room, size, maxPayload int64) error {
	if maxPayload <= 0 || size+room <= maxPayload {
		return nil
	}
	return &MessageTooLargeError{Size: size, MaxPayload: maxPayload, Room: room}
}

func pastMaxPayload(size, maxPayload int64) error {
	return &MessageTooLargeError{Size: size, MaxPayload: maxPayload}
}

type MessageTooLargeError struct {
	Size, Data, MaxPayload, Room int64
}

func (e *MessageTooLargeError) Error() string {
	if e.Data > 0 {
		return fmt.Sprintf("%s: a message of %d bytes, which reaches a session in a relay frame of %d bytes with the relay's headers, against the server's max payload of %d bytes",
			ErrTooLarge, e.Data, e.Size, e.MaxPayload)
	}
	refusal := fmt.Sprintf("%s: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, e.Size, e.MaxPayload)
	if e.Room > 0 {
		refusal += fmt.Sprintf(", of which a copy for a session leaves %d bytes free for a later copy's headers", e.Room)
	}
	return refusal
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
