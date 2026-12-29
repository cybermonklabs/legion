package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (c *Client) checkSend(msg *nats.Msg) error {
	return copyPayloadTooLarge(int64(len(msg.Data)), msg.Header, c.payloadLimit())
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
	return c.tooLargeUnder(item, KeyedMsgID(item, item.Topic))
}

func (c *Client) tooLargeUnder(item contracts.Envelope, msgID string) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	if c.publishPathOf(item.Topic) != overJetStream {
		return payloadTooLarge(size, maxPayload)
	}
	header, err := c.envelopeHeader(item.Topic, item, msgID, nil, nil)
	if err != nil {
		return err
	}
	return ownTopicTooLarge(size, header, item.Topic, maxPayload)
}

func (c *Client) TooLargeToStore(item contracts.Envelope, msgID string) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	header, err := c.envelopeHeader(item.Topic, item, msgID, nil, nil)
	if err != nil {
		return err
	}
	return copyPayloadTooLarge(size, header, maxPayload)
}

func (c *Client) RelayFrameTooLarge(subject string, item contracts.Envelope, msgID string, keep Keep) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	header, err := c.envelopeHeader(subject, item, msgID, keep.WriterCopy, keep.header())
	if err != nil {
		return err
	}
	if _, _, err := fitHeader(size, header, item, maxPayload); err != nil {
		return err
	}
	return relayFrameTooLarge(size, subject, maxPayload)
}

// RoleCopyAdmissionTooLarge reserves a keyed takeover copy only while the original sender awaits acceptance.
func (c *Client) RoleCopyAdmissionTooLarge(subject string, item contracts.Envelope, keep Keep) error {
	if c.messageIDKey == nil || !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return nil
	}
	maxPayload := c.payloadLimit()
	if maxPayload <= 0 {
		return nil
	}
	role := item.Role
	if named, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		role = named
	}
	claim, err := contracts.RoleClaimOf(role)
	if role == "" || err != nil {
		return nil
	}
	key := strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
	copy := item
	copy.DedupeKey = TakenFrameDedupeKey(key, item.Source, math.MaxUint64)
	copy.HolderEpoch = nil
	size, ok := encodedBytes(copy)
	if !ok {
		return nil
	}
	if keep.Since.IsZero() {
		if item.KeptAt != nil {
			keep.Since = time.UnixMilli(*item.KeptAt)
		} else {
			keep.Since = time.UnixMilli(math.MaxInt64)
		}
	}
	keep.Receipt = KeptReceipt{}
	if keep.Origin == "" {
		keep.Origin = subject
	}
	keptSubject := KeptRoleSubject(claim.Key)
	if keep.For > 0 {
		keptSubject = KeptRoleForSubject(keep.For, claim.Key)
	}
	identity := &KeptCopyIdentity{Key: key, Role: claim.Key, Frame: math.MaxUint64, Attempt: 1}
	header, err := c.envelopeHeader(keptSubject, copy, identity.LogicalID(), identity, keep.header())
	if err != nil {
		return err
	}
	_, _, err = fitHeader(size, header, copy, maxPayload)
	return err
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
	if err := copyPayloadTooLarge(size, header, maxPayload); err != nil {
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

const maxHeaderBytes = 65_535

type MessageTooLargeError struct {
	Size, Data, MaxPayload int64
	HeaderBytes           int64
}

func (e *MessageTooLargeError) Error() string {
	if e.HeaderBytes > maxHeaderBytes {
		return fmt.Sprintf("%s: a header block of %d bytes against JetStream's maximum of %d bytes", ErrTooLarge, e.HeaderBytes, maxHeaderBytes)
	}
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

func msgIDHeader(msgID physicalMessageID) nats.Header {
	if msgID == "" {
		return nil
	}
	return nats.Header{nats.MsgIdHdr: []string{string(msgID)}}
}

func withMsgID(header nats.Header, msgID physicalMessageID) nats.Header {
	if msgID == "" {
		return header
	}
	if header == nil {
		return msgIDHeader(msgID)
	}
	header = maps.Clone(header)
	header.Set(nats.MsgIdHdr, string(msgID))
	return header
}

type byteCount int64

func (n *byteCount) Write(p []byte) (int, error) {
	*n += byteCount(len(p))
	return len(p), nil
}
