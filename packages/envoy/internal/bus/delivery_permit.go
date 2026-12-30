package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// ControllerDeliveryPermits carries the broker witnesses for automatic delivery.
	ControllerDeliveryPermits = KeptTopicPrefix + "delivery-permit."
	batchID                   = "Nats-Batch-Id"
	batchSequence             = "Nats-Batch-Sequence"
	batchCommit               = "Nats-Batch-Commit"
)

// DeliveryPermit identifies the original, stored authorization for one notification write.
type DeliveryPermit = listenerwire.ControllerDeliveryPermit

// DeliveryPermitResult is the broker's durable verdict on a permit.
type DeliveryPermitResult string

const (
	DeliveryPermitPending   DeliveryPermitResult = "pending"
	DeliveryPermitCommitted DeliveryPermitResult = "committed"
	DeliveryPermitCanceled  DeliveryPermitResult = "canceled"
)

// ErrDeliveryPermitLost means the original authorization can no longer be used.
var ErrDeliveryPermitLost = errors.New("the delivery permit changed or no longer exists")

// PrepareDeliveryPermit stores the nonzero sequence that commit and cancellation must both match.
func (c *Client) PrepareDeliveryPermit(ctx context.Context, id string) (DeliveryPermit, error) {
	if !ConcreteSubject(id) || bytes.ContainsRune([]byte(id), '.') {
		return DeliveryPermit{}, fmt.Errorf("invalid delivery permit ID %q", id)
	}
	header := expectLastSubjectSequence(0)
	header.Set(nats.ExpectedStreamHdr, Stream)
	ack, err := c.publishStoredRaw(ctx, ControllerDeliveryPermits+id, []byte(DeliveryPermitPending), header)
	if err != nil {
		return DeliveryPermit{}, err
	}
	return DeliveryPermit{ID: id, Sequence: ack.Sequence}, nil
}

func deliveryPermitSubject(p DeliveryPermit) (string, error) {
	if p.Sequence == 0 || !ConcreteSubject(p.ID) || bytes.ContainsRune([]byte(p.ID), '.') {
		return "", ErrDeliveryPermitLost
	}
	return ControllerDeliveryPermits + p.ID, nil
}

// CommitDeliveryPermit stores the effect and the permit's final verdict in one JetStream commit.
func (c *Client) CommitDeliveryPermit(ctx context.Context, permit DeliveryPermit, effect nats.Msg) (StoredAck, error) {
	return c.commitDeliveryPermit(ctx, permit, effect, "", nil, time.Time{}, nil)
}

func (c *Client) commitDeliveryPermit(ctx context.Context, permit DeliveryPermit, effect nats.Msg, duplicateSubject string, fit func(*nats.Msg) error, forwardDeadline time.Time, beforePublish func() error) (StoredAck, error) {
	return c.commitDeliveryPermitAt(ctx, permit, effect, duplicateSubject, fit, forwardDeadline, beforePublish, 0)
}

func (c *Client) commitDeliveryPermitAt(ctx context.Context, permit DeliveryPermit, effect nats.Msg, duplicateSubject string, fit func(*nats.Msg) error, forwardDeadline time.Time, beforePublish func() error, frontier uint64) (StoredAck, error) {
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return StoredAck{}, err
	}
	if effect.Subject == subject {
		return StoredAck{}, fmt.Errorf("invalid reserved notification subject %q", effect.Subject)
	}
	if !StreamCaptures(effect.Subject) {
		if duplicateSubject == "" || guardedNoticeSession(effect) == "" {
			return StoredAck{}, fmt.Errorf("invalid reserved notification subject %q", effect.Subject)
		}
		captured, err := c.CapturesNow(ctx, effect.Subject)
		if err != nil {
			return StoredAck{}, err
		}
		if !captured {
			return StoredAck{}, subjectNotDeployed(effect.Subject)
		}
	}
	witness := &nats.Msg{Subject: subject, Data: []byte(DeliveryPermitCommitted), Header: expectLastSubjectSequence(permit.Sequence)}
	witness.Header.Set(nats.ExpectedStreamHdr, Stream)
	witness.Header.Set(batchID, permit.ID)
	witness.Header.Set(batchSequence, "1")
	if frontier != 0 {
		witness.Header.Set(nats.ExpectedLastSeqHdr, strconv.FormatUint(frontier, 10))
	}
	staged := []*nats.Msg{witness}
	if duplicateSubject != "" {
		duplicate := &nats.Msg{Subject: duplicateSubject, Data: []byte(permit.ID), Header: expectLastSubjectSequence(0)}
		duplicate.Header.Set(nats.ExpectedStreamHdr, Stream)
		duplicate.Header.Set(batchID, permit.ID)
		duplicate.Header.Set(batchSequence, "2")
		staged = append(staged, duplicate)
	}
	count := uint64(len(staged) + 1)
	effect.Header = maps.Clone(effect.Header)
	if effect.Header == nil {
		effect.Header = nats.Header{}
	}
	effect.Header.Set(nats.ExpectedStreamHdr, Stream)
	effect.Header.Set(batchID, permit.ID)
	effect.Header.Set(batchSequence, strconv.FormatUint(count, 10))
	effect.Header.Set(batchCommit, "1")
	if fit != nil {
		if err := fit(&effect); err != nil {
			return StoredAck{}, err
		}
	}
	if err := c.checkSend(&effect); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := clock.WithShownTimeout(c.publishAcknowledgementClock, ctx, PublishBound)
	defer cancel()
	forward := ctx
	if !forwardDeadline.IsZero() {
		var cancelForward context.CancelFunc
		forward, cancelForward = context.WithDeadline(ctx, forwardDeadline)
		defer cancelForward()
	}
	watch, err := c.watchForSend(forward)
	if err != nil {
		return StoredAck{}, err
	}
	watch.beforePublish = beforePublish
	var forwardRemaining time.Duration
	if !forwardDeadline.IsZero() {
		forwardRemaining = time.Until(forwardDeadline)
		if forwardRemaining <= 0 {
			return StoredAck{}, context.DeadlineExceeded
		}
	}
	for _, message := range staged {
		ack, err := c.requestConfirmedOn(ctx, watch, message, false, 0)
		if err != nil {
			return StoredAck{}, err
		}
		if len(ack.Data) != 0 {
			return StoredAck{}, checkedDeliveryPermitAck(ack.Data, permit.ID, count)
		}
	}
	if !forwardDeadline.IsZero() {
		var cancelForward context.CancelFunc
		ctx, cancelForward = context.WithTimeout(ctx, forwardRemaining)
		defer cancelForward()
	}
	last, err := c.requestConfirmedOn(ctx, watch, &effect, false, 0)
	if err != nil {
		return StoredAck{}, unacknowledged(err, !RequestUnsent(err) && !errors.Is(err, ErrUnsent))
	}
	ack, err := parseDeliveryPermitAck(last.Data, permit.ID, count)
	if err != nil {
		return StoredAck{}, err
	}
	return StoredAck{Sequence: ack.Sequence}, nil
}

func checkedDeliveryPermitAck(data []byte, id string, count uint64) error {
	_, err := parseDeliveryPermitAck(data, id, count)
	if err == nil {
		return fmt.Errorf("%w: the broker answered a commit before all parts were sent", ErrUnacknowledged)
	}
	return err
}

func parseDeliveryPermitAck(data []byte, id string, count uint64) (nats.PubAck, error) {
	var reply struct {
		nats.PubAck
		Error *nats.APIError `json:"error"`
		Batch string         `json:"batch"`
		Count uint64         `json:"count"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return nats.PubAck{}, fmt.Errorf("%w: decode the delivery permit acknowledgement: %w", ErrUnacknowledged, err)
	}
	if reply.Error != nil {
		if preconditionLost(reply.Error) {
			return nats.PubAck{}, fmt.Errorf("%w: %w", ErrDeliveryPermitLost, reply.Error)
		}
		return nats.PubAck{}, storedRefusal(reply.Error)
	}
	if reply.Stream != Stream || reply.Sequence == 0 || reply.Batch != id || reply.Count != count {
		return nats.PubAck{}, fmt.Errorf("%w: the broker did not confirm all parts of delivery permit %s", ErrUnacknowledged, id)
	}
	return reply.PubAck, nil
}

// ResolveDeliveryPermit cancels a pending permit or returns the outcome that won the broker race.
func (c *Client) ResolveDeliveryPermit(ctx context.Context, permit DeliveryPermit) (DeliveryPermitResult, error) {
	result, _, err := c.resolveDeliveryPermit(ctx, permit)
	return result, err
}

func (c *Client) resolveDeliveryPermit(ctx context.Context, permit DeliveryPermit) (DeliveryPermitResult, StoredMessage, error) {
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return "", StoredMessage{}, err
	}
	header := expectLastSubjectSequence(permit.Sequence)
	header.Set(nats.ExpectedStreamHdr, Stream)
	if _, err := c.publishStoredRaw(ctx, subject, []byte(DeliveryPermitCanceled), header); err == nil {
		return DeliveryPermitCanceled, StoredMessage{}, nil
	}
	message, err := c.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return "", StoredMessage{}, ErrDeliveryPermitLost
	}
	if err != nil {
		return "", StoredMessage{}, err
	}
	result := DeliveryPermitResult(message.Data)
	if message.Sequence <= permit.Sequence || (result != DeliveryPermitCommitted && result != DeliveryPermitCanceled) {
		return "", StoredMessage{}, fmt.Errorf("%w: no final broker result for delivery permit %s", ErrUnacknowledged, permit.ID)
	}
	return result, message, nil
}
