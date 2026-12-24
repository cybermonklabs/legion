package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	DirectSendReceiptPrefix  = "envoy.private.direct_send."
	DirectSendOriginSubject  = DirectSendReceiptPrefix + "origin.*.*.*"
	DirectSendHandledSubject = DirectSendReceiptPrefix + "handled.*.*.*.*.*.*"
	FirstHandlingEpochPrefix = "receipt-v1-"
	FirstHandlingHeader      = "Envoy-First-Handling"
	directSendAttemptHeader  = "Envoy-Direct-Send-Attempt"
	directSendMessageHeader  = "Envoy-Direct-Send-Message"
	directSendEventHeader    = "Envoy-Direct-Send-Event"
)

func FirstHandlingKey(key string) bool {
	parsed, err := uuid.Parse(key)
	return err == nil && parsed.String() == key
}

func FirstHandlingEpoch(epoch string) bool {
	key, ok := strings.CutPrefix(epoch, FirstHandlingEpochPrefix)
	receiver, connection, split := strings.Cut(key, ".")
	return ok && split && FirstHandlingKey(receiver) && FirstHandlingKey(connection)
}

func FirstHandlingToken(token string) bool {
	if len(token) != 26 {
		return false
	}
	for i := range len(token) {
		b := token[i]
		if (b < 'A' || b > 'Z') && (b < '2' || b > '7') {
			return false
		}
	}
	return true
}

type DirectSendAttempt struct {
	Session string
	Message string
	Attempt int
}

func (key DirectSendAttempt) suffix() string {
	if !consumerNameToken(key.Session) || !FirstHandlingKey(key.Message) || key.Attempt < 1 {
		return ""
	}
	return key.Session + "." + key.Message + "." + strconv.Itoa(key.Attempt)
}

type DirectSendPublication struct {
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
	EventID  string `json:"event_id"`
	Epoch    string `json:"epoch"`
}

func (p DirectSendPublication) suffix() string {
	if !p.valid() {
		return ""
	}
	return p.StreamID + "." + strconv.FormatUint(p.Sequence, 10) + "." + p.EventID
}

func (p DirectSendPublication) valid() bool {
	return consumerNameToken(p.StreamID) && p.Sequence != 0 && consumerNameToken(p.EventID) && FirstHandlingEpoch(p.Epoch)
}

func (c *Client) PublishEnrolledDirectSend(ctx context.Context, item contracts.Envelope, send listenerwire.DirectSend, epoch string) (StoredAck, error) {
	header := nats.Header{}
	header.Set(FirstHandlingHeader, epoch)
	header.Set(directSendAttemptHeader, strconv.Itoa(send.Attempt))
	header.Set(directSendMessageHeader, send.MessageID)
	header.Set(directSendEventHeader, item.EventID)
	return c.publishAckOnAs(ctx, item, true, header, ForwardMsgID(item.DedupeKey, item.Topic))
}

func DirectSendOnFrame(sessionID, streamID string, msg SessionMessage) (DirectSendAttempt, DirectSendPublication) {
	if msg.Subject != contracts.LegacyAgentSubject(sessionID) {
		return DirectSendAttempt{}, DirectSendPublication{}
	}
	epoch := msg.Header.Get(FirstHandlingHeader)
	if !FirstHandlingEpoch(epoch) {
		return DirectSendAttempt{}, DirectSendPublication{}
	}
	attempt, _ := strconv.Atoi(msg.Header.Get(directSendAttemptHeader))
	key := DirectSendAttempt{Session: sessionID, Message: msg.Header.Get(directSendMessageHeader), Attempt: attempt}
	pub := DirectSendPublication{StreamID: streamID, Sequence: msg.StreamSeq, EventID: msg.Header.Get(directSendEventHeader), Epoch: epoch}
	if !FirstHandlingKey(key.Message) || key.Attempt < 1 ||
		streamID == "" || pub.EventID == "" || msg.StreamSeq == 0 || serverWroteHeaders(msg.Header) {
		return DirectSendAttempt{}, DirectSendPublication{}
	}
	return key, pub
}

func (c *Client) RecordDirectSendOrigin(ctx context.Context, key DirectSendAttempt, pub DirectSendPublication) error {
	attempt := key.suffix()
	if attempt == "" || !pub.valid() {
		return ErrInvalidSubject
	}
	return writeDirectSendRecord(ctx, c, DirectSendReceiptPrefix+"origin."+attempt, pub)
}

type directSendHandled struct {
	Publication DirectSendPublication `json:"publication"`
	Key         string                `json:"key"`
	Token       string                `json:"token"`
	At          time.Time             `json:"at"`
}

func (c *Client) RecordDirectSendHandling(ctx context.Context, key DirectSendAttempt, pub DirectSendPublication, requestKey, token string, at time.Time) error {
	attempt := key.suffix()
	if attempt == "" || !FirstHandlingKey(requestKey) || !FirstHandlingToken(token) || at.IsZero() {
		return ErrInvalidSubject
	}
	publication := pub.suffix()
	if publication == "" {
		return ErrInvalidSubject
	}
	return writeDirectSendRecord(ctx, c, DirectSendReceiptPrefix+"handled."+attempt+"."+publication, directSendHandled{pub, requestKey, token, at.UTC()})
}

func writeDirectSendRecord[T comparable](ctx context.Context, c *Client, subject string, value T) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	header := expectLastSubjectSequence(0)
	header.Set(nats.MsgIdHdr, subject)
	ack, err := c.publishStoredRaw(writeCtx, subject, data, header)
	cancel()
	if err == nil && !ack.Duplicate {
		return nil
	}
	if err == nil || IsCASConflict(err) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, context.DeadlineExceeded) {
		stored, found, readErr := readDirectSendRecord[T](ctx, c, subject)
		if readErr == nil && found && stored == value {
			return nil
		}
		if readErr != nil || !found {
			return errors.Join(err, readErr, nats.ErrMsgNotFound)
		}
		return ErrCursorMoved
	}
	return err
}

func readDirectSendRecord[T any](ctx context.Context, c *Client, subject string) (T, bool, error) {
	var value T
	stored, err := c.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return value, false, nil
	}
	if err != nil {
		return value, false, err
	}
	if stored.Subject != subject || stored.MsgID != subject || stored.serverWritten || stored.Sequence == 0 || json.Unmarshal(stored.Data, &value) != nil {
		return value, false, fmt.Errorf("invalid direct Send record")
	}
	return value, true, nil
}

func (c *Client) DirectSendReceivedAt(ctx context.Context, session, message string, attempt int, requestKey, token string) (time.Time, string, error) {
	key := DirectSendAttempt{session, message, attempt}.suffix()
	if key == "" || !FirstHandlingKey(requestKey) || !FirstHandlingToken(token) {
		return time.Time{}, "", nil
	}
	origin, err := awaitDirectSendRecord[DirectSendPublication](ctx, c, DirectSendReceiptPrefix+"origin."+key)
	publication := origin.suffix()
	if err != nil || publication == "" {
		return time.Time{}, "", err
	}
	handled, err := awaitDirectSendRecord[directSendHandled](ctx, c, DirectSendReceiptPrefix+"handled."+key+"."+publication)
	if err != nil || handled.Publication != origin || handled.Key != requestKey || handled.Token != token || handled.At.IsZero() {
		return time.Time{}, "", err
	}
	streamID, err := c.StreamID(ctx)
	if err != nil || streamID != origin.StreamID {
		return time.Time{}, "", err
	}
	return handled.At, origin.EventID, nil
}

func awaitDirectSendRecord[T any](ctx context.Context, c *Client, subject string) (T, error) {
	for {
		value, found, err := readDirectSendRecord[T](ctx, c, subject)
		if found || err != nil {
			return value, err
		}
		if err := clock.Real().Sleep(ctx, 25*time.Millisecond); err != nil {
			return value, err
		}
	}
}
