package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (c *Client) checkSend(msg *nats.Msg) error {
	return copyPayloadTooLarge(int64(len(msg.Data)), msg.Header, c.payloadLimit())
}

func windowSendTooLarge(msg *nats.Msg, laterCopy bool, limit int64) error {
	room := int64(0)
	if !laterCopy && leavesOriginRoom(msg.Subject) {
		room = native.OriginHeaderRoomBytes
	}
	return copyTooLargeLeaving(room, int64(len(msg.Data)), msg.Header, limit)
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
	header, err := c.envelopeHeader(item.Topic, item, msgID, nil, nil)
	if err != nil {
		return err
	}
	return ownTopicTooLarge(size, header, item.Topic, maxPayload)
}

// FirstCopyTooLarge refuses item where its first copy, stored under msgID with keep's headers, would be too
// large. A copy of Dispatch's, or one marked with a role, must leave native.OriginHeaderRoomBytes free under
// the server's max payload; keep's origin header is not counted, since that room is its place. Any other
// message is held to TooLargeToPublishAs.
func (c *Client) FirstCopyTooLarge(item contracts.Envelope, msgID string, keep Keep) error {
	if !needsOriginRoom(item) {
		return c.TooLargeToPublishAs(item, msgID)
	}
	keep.Origin = ""
	return c.sessionCopyTooLarge(item, msgID, keep.header())
}

// AutomaticFirstCopyTooLarge is FirstCopyTooLarge for a first copy that PublishAutomaticEnvelope stores.
// It also counts the headers that the automatic publish adds to the copy: the recipient's epoch, the
// expected stream and the three headers of its batch. The publish reads the epoch again and the epoch
// can change before it, so the check counts the widest epoch.
func (c *Client) AutomaticFirstCopyTooLarge(item contracts.Envelope, msgID string, keep Keep) error {
	if !needsOriginRoom(item) {
		return c.FirstCopyTooLarge(item, msgID, keep)
	}
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	keep.Origin = ""
	header, err := c.envelopeHeader(item.Topic, item, msgID, nil, keep.header())
	if err != nil {
		return err
	}
	return copyTooLargeLeaving(native.OriginHeaderRoomBytes, size, automaticCopyHeader(header, item), maxPayload)
}

func automaticCopyHeader(header nats.Header, item contracts.Envelope) nats.Header {
	if header == nil {
		header = nats.Header{}
	}
	text := strconv.FormatUint(math.MaxUint64, 10)
	header.Set(ControllerDeliveryEpochHeader, text)
	staged := "2"
	if messageID := header.Get(nats.MsgIdHdr); messageID != "" {
		staged = "3"
		if item.ControllerDelivery == ControllerDeliveryArchitect {
			header.Set(nats.MsgIdHdr, messageID+":epoch:"+text)
		}
	}
	header.Set(nats.ExpectedStreamHdr, Stream)
	header.Set(batchID, uuid.Nil.String())
	header.Set(batchSequence, staged)
	header.Set(batchCommit, "1")
	return header
}

func needsOriginRoom(item contracts.Envelope) bool {
	return item.Source == "dispatch" || item.Role != ""
}

func (c *Client) sessionCopyTooLarge(item contracts.Envelope, msgID string, header nats.Header) error {
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	header, err := c.envelopeHeader(item.Topic, item, msgID, nil, maps.Clone(header))
	if err != nil {
		return err
	}
	return copyTooLargeLeaving(native.OriginHeaderRoomBytes, size, header, maxPayload)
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
	if _, _, err := fitHeader(size, header, item, maxPayload, c.SourceCheckEnabled()); err != nil {
		return err
	}
	return relayFrameTooLarge(size, subject, maxPayload)
}

// KeyedKeptCopyTooLarge checks a supplied admission copy without changing keyless acceptance.
func (c *Client) KeyedKeptCopyTooLarge(subject string, item contracts.Envelope, msgID string, keep Keep) error {
	if c.messageIDKey == nil {
		return nil
	}
	size, maxPayload, measured := c.measured(item)
	if !measured {
		return nil
	}
	if _, _, kept := ParseKeptRoleSubject(subject); !kept {
		return ErrInvalidKeptIdentity
	}
	header, err := c.envelopeHeader(subject, item, msgID, keep.WriterCopy, keep.header())
	if err != nil {
		return err
	}
	_, _, err = fitHeader(size, header, item, maxPayload, c.SourceCheckEnabled())
	return err
}

func (c *Client) measured(item contracts.Envelope) (size, maxPayload int64, ok bool) {
	maxPayload = c.payloadLimit()
	if maxPayload <= 0 {
		return 0, 0, false
	}
	size, err := copyrules.EncodedBytes(item.ForBroker())
	return size, maxPayload, err == nil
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

const maxHeaderBytes = 65_535

type MessageTooLargeError struct {
	Size, Data, MaxPayload, Room int64
	HeaderBytes                  int64
}

func (e *MessageTooLargeError) Error() string {
	if e.HeaderBytes > maxHeaderBytes {
		return fmt.Sprintf("%s: a header block of %d bytes against JetStream's maximum of %d bytes", ErrTooLarge, e.HeaderBytes, maxHeaderBytes)
	}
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
