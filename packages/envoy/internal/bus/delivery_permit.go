package bus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// ControllerDeliveryPermits carries the broker witnesses for automatic delivery.
	ControllerDeliveryPermits = KeptTopicPrefix + "delivery-permit."
	// expectedLastSubjectSequenceSubject names the subject whose last sequence a write's
	// Nats-Expected-Last-Subject-Sequence must match, where that is not the write's own subject.
	expectedLastSubjectSequenceSubject = "Nats-Expected-Last-Subject-Sequence-Subject"
	// deliveryEffectSubjectHeader names, on a permit's seal and on its close, the subject of the one
	// effect that the seal admits.
	deliveryEffectSubjectHeader = "Envoy-Delivery-Effect-Subject"
	// deliveryEffectSequenceHeader names, on a committed permit, the stream sequence of its effect.
	deliveryEffectSequenceHeader = "Envoy-Delivery-Effect-Sequence"
	// deliveryPermitSealHeader names, on an effect that keeps its own sequence condition, the seal
	// that admits it: the permit's subject and the seal's sequence in 20 digits (ownFenceUnderSeal).
	deliveryPermitSealHeader = "Envoy-Delivery-Permit-Seal"
	// ownFenceWrites bounds the writes of an effect that keeps its own sequence condition: each
	// write after the first holds to the stream's last sequence as read after the refusal before it.
	ownFenceWrites = 8
	// deliveryPermitRecordWrites bounds the records that a resolve writes on a permit's subject after
	// its cancel fails: a close and a verdict, and the same again where a concurrent writer moves first.
	deliveryPermitRecordWrites = 6
)

// DeliveryPermit identifies the original, stored authorization for one notification write.
type DeliveryPermit = listenerwire.ControllerDeliveryPermit

// DeliveryPermitResult is the broker's durable verdict on a permit.
type DeliveryPermitResult string

const (
	DeliveryPermitPending   DeliveryPermitResult = "pending"
	DeliveryPermitCommitted DeliveryPermitResult = "committed"
	DeliveryPermitCanceled  DeliveryPermitResult = "canceled"
	// deliveryPermitSealed replaces pending and admits the permit's one effect. It is no verdict.
	deliveryPermitSealed DeliveryPermitResult = "sealed"
	// deliveryPermitClosed follows a seal so that no effect can be stored under it any more. It is no
	// verdict: the resolve that wrote it looks for the effect and writes one.
	deliveryPermitClosed DeliveryPermitResult = "closed"
)

// ErrDeliveryPermitLost means the original authorization can no longer be used.
var ErrDeliveryPermitLost = errors.New("the delivery permit changed or no longer exists")

// errStoredByAnotherWrite means that the stream holds the effect's message ID from a write that is
// not this permit's: the permit stores no effect.
var errStoredByAnotherWrite = errors.New("the stream holds the effect's message ID from another write")

// errPermitUnsettled means that a permit's last record is no verdict yet.
var errPermitUnsettled = errors.New("the delivery permit has no verdict yet")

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

// deliveryPermitRecord is a record on permit's subject, stored only while the subject's last
// record has sequence expected (0 for none).
func deliveryPermitRecord(permit DeliveryPermit, result DeliveryPermitResult, expected uint64) *nats.Msg {
	msg := &nats.Msg{Subject: ControllerDeliveryPermits + permit.ID, Data: []byte(result), Header: expectLastSubjectSequence(expected)}
	msg.Header.Set(nats.ExpectedStreamHdr, Stream)
	return msg
}

// deliveryPermitSeal replaces permit's pending record and admits one effect on effectSubject. A
// nonzero frontier also holds the seal to the stream's last sequence.
func deliveryPermitSeal(permit DeliveryPermit, effectSubject string, frontier uint64) *nats.Msg {
	seal := deliveryPermitRecord(permit, deliveryPermitSealed, permit.Sequence)
	seal.Header.Set(deliveryEffectSubjectHeader, effectSubject)
	if frontier != 0 {
		seal.Header.Set(nats.ExpectedLastSeqHdr, strconv.FormatUint(frontier, 10))
	}
	return seal
}

// deliveryPermitFence is the condition that an effect carries on the last sequence of a subject
// (its own where it names none). The commit moves it to the effect's seal.
type deliveryPermitFence struct {
	subject  string
	sequence string
}

// deliveryPermitFenceOf reads effect's own sequence condition.
func deliveryPermitFenceOf(effect *nats.Msg) (deliveryPermitFence, bool) {
	sequence := effect.Header.Get(nats.ExpectedLastSubjSeqHdr)
	if sequence == "" {
		return deliveryPermitFence{}, false
	}
	return deliveryPermitFence{subject: cmp.Or(effect.Header.Get(expectedLastSubjectSequenceSubject), effect.Subject), sequence: sequence}, true
}

// takeDeliveryPermitFence removes effect's own sequence condition and returns it.
func takeDeliveryPermitFence(effect *nats.Msg) (deliveryPermitFence, bool) {
	fence, fenced := deliveryPermitFenceOf(effect)
	if !fenced {
		return deliveryPermitFence{}, false
	}
	effect.Header.Del(nats.ExpectedLastSubjSeqHdr)
	effect.Header.Del(expectedLastSubjectSequenceSubject)
	return fence, true
}

// fencedDeliveryPermitSeal is the seal of an effect that carries its own sequence condition. The
// seal holds to that condition, and to the stream's last sequence frontier in place of the pending
// record: the caller read the pending record as permit's last before it read frontier.
func fencedDeliveryPermitSeal(permit DeliveryPermit, effectSubject string, frontier uint64, fence deliveryPermitFence) *nats.Msg {
	seal := deliveryPermitSeal(permit, effectSubject, frontier)
	seal.Header.Set(nats.ExpectedLastSubjSeqHdr, fence.sequence)
	seal.Header.Set(expectedLastSubjectSequenceSubject, fence.subject)
	return seal
}

// deliveryPermitCommit records that the effect under the seal at sequence seal is stored at effect.
func deliveryPermitCommit(permit DeliveryPermit, seal, effect uint64) *nats.Msg {
	commit := deliveryPermitRecord(permit, DeliveryPermitCommitted, seal)
	commit.Header.Set(deliveryEffectSequenceHeader, strconv.FormatUint(effect, 10))
	return commit
}

// underSeal holds a write to the seal at sequence seal on permitSubject: the stream stores it only
// while that seal is the last record there. The sequence takes 20 digits, the width of the largest,
// so a message measured before its seal is written is stored at the size it was measured at.
func underSeal(header nats.Header, permitSubject string, seal uint64) {
	header.Set(nats.ExpectedLastSubjSeqHdr, fmt.Sprintf("%020d", seal))
	header.Set(expectedLastSubjectSequenceSubject, permitSubject)
}

// ownFenceUnderSeal holds a write that keeps its own sequence condition to the seal at sequence seal
// on permitSubject: the stream stores it only while the stream's last sequence is last, where the
// writer read the seal as permitSubject's last record at last or after it (ownFenceFrontier). The
// write names its seal for storedUnderSeal. Both sequences take 20 digits, as in underSeal.
func ownFenceUnderSeal(header nats.Header, permitSubject string, seal, last uint64) {
	header.Set(nats.ExpectedLastSeqHdr, fmt.Sprintf("%020d", last))
	header.Set(deliveryPermitSealHeader, ownFenceSeal(permitSubject, seal))
}

func ownFenceSeal(permitSubject string, seal uint64) string {
	return fmt.Sprintf("%s %020d", permitSubject, seal)
}

// storedUnderSeal reports whether stored was written under the seal at sequence seal on permitSubject.
// A write that names its seal (ownFenceUnderSeal) counts only where the stream stored it right after
// the last sequence that it held to, at or after the seal.
func storedUnderSeal(stored StoredMessage, permitSubject string, seal uint64) bool {
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		return false
	}
	if named := header.Get(deliveryPermitSealHeader); named != "" {
		last, err := strconv.ParseUint(header.Get(nats.ExpectedLastSeqHdr), 10, 64)
		return err == nil && named == ownFenceSeal(permitSubject, seal) && last >= seal && stored.Sequence == last+1
	}
	if header.Get(expectedLastSubjectSequenceSubject) != permitSubject {
		return false
	}
	sequence, err := strconv.ParseUint(header.Get(nats.ExpectedLastSubjSeqHdr), 10, 64)
	return err == nil && sequence == seal
}

// CommitDeliveryPermit stores the effect under the permit and then the permit's final verdict.
func (c *Client) CommitDeliveryPermit(ctx context.Context, permit DeliveryPermit, effect nats.Msg) (StoredAck, error) {
	return c.commitDeliveryPermit(ctx, permit, effect, "", nil, time.Time{}, nil)
}

func (c *Client) commitDeliveryPermit(ctx context.Context, permit DeliveryPermit, effect nats.Msg, duplicateSubject string, fit func(*nats.Msg) error, forwardDeadline time.Time, beforePublish func() error) (StoredAck, error) {
	return c.commitDeliveryPermitAt(ctx, permit, effect, duplicateSubject, fit, forwardDeadline, beforePublish, 0)
}

// commitDeliveryPermitAt writes one message at a time, each with its expected sequence, in an order
// where a run broken off after any write leaves no stored effect without a committed permit and no
// committed permit without its effect:
//
//  1. the duplicate marker, where duplicateSubject names one;
//  2. the seal, which replaces the pending record, so that a cancel no longer holds. Given a
//     frontier, an effect's own sequence condition moves to its seal, which then holds to the
//     stream's last sequence frontier in place of the pending record;
//  3. the effect, which the stream stores only while the seal is the permit subject's last record:
//     the effect is the write that makes the permit valid. With no frontier, an effect keeps its own
//     sequence condition and holds to the seal through the stream's last sequence (writeDeliveryEffect);
//  4. the committed record, which names the effect's sequence.
//
// A resolve that finds the seal closes it, so no effect can follow, looks for the effect between
// the seal and the close, and records committed or canceled (resolveDeliveryPermit).
func (c *Client) commitDeliveryPermitAt(ctx context.Context, permit DeliveryPermit, effect nats.Msg, duplicateSubject string, fit func(*nats.Msg) error, forwardDeadline time.Time, beforePublish func() error, frontier uint64) (StoredAck, error) {
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return StoredAck{}, err
	}
	if effect.Subject == subject || !streamCanCapture(effect.Subject) {
		return StoredAck{}, fmt.Errorf("invalid reserved notification subject %q", effect.Subject)
	}
	effect.Header = maps.Clone(effect.Header)
	if effect.Header == nil {
		effect.Header = nats.Header{}
	}
	fence, ownFence := deliveryPermitFenceOf(&effect)
	ownFence = ownFence && frontier == 0
	fenced := false
	if !ownFence {
		fence, fenced = takeDeliveryPermitFence(&effect)
	}
	effect.Header.Set(nats.ExpectedStreamHdr, Stream)
	// The effect is measured with the widest sequences that its conditions can name.
	if ownFence {
		ownFenceUnderSeal(effect.Header, subject, math.MaxUint64, math.MaxUint64)
	} else {
		underSeal(effect.Header, subject, math.MaxUint64)
	}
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
	if duplicateSubject != "" {
		if err := c.markDelivery(ctx, watch, duplicateSubject, permit); err != nil {
			return StoredAck{}, err
		}
	}
	seal := deliveryPermitSeal(permit, effect.Subject, frontier)
	if fenced {
		seal = fencedDeliveryPermitSeal(permit, effect.Subject, frontier, fence)
	}
	sealed, err := c.writeDeliveryPart(ctx, watch, seal)
	if err != nil {
		return StoredAck{}, err
	}
	if !forwardDeadline.IsZero() {
		var cancelForward context.CancelFunc
		ctx, cancelForward = context.WithTimeout(ctx, forwardRemaining)
		defer cancelForward()
	}
	stored, err := c.writeDeliveryEffect(ctx, watch, &effect, subject, sealed.Sequence, ownFence, fence)
	if err != nil {
		return StoredAck{}, err
	}
	if stored.Duplicate {
		held, err := c.storedMessage(ctx, struct {
			Sequence uint64 `json:"seq"`
		}{Sequence: stored.Sequence}, leaderReadTry)
		if err != nil {
			return StoredAck{}, fmt.Errorf("%w: read the stored copy of the effect's message ID: %w", ErrUnacknowledged, err)
		}
		if !storedUnderSeal(held, subject, sealed.Sequence) {
			if _, err := c.writeDeliveryPart(ctx, watch, deliveryPermitRecord(permit, DeliveryPermitCanceled, sealed.Sequence)); err != nil {
				return StoredAck{}, errors.Join(errStoredByAnotherWrite, err)
			}
			return StoredAck{}, errStoredByAnotherWrite
		}
	}
	if _, err := c.writeDeliveryPart(ctx, watch, deliveryPermitCommit(permit, sealed.Sequence, stored.Sequence)); err != nil {
		return StoredAck{}, fmt.Errorf("%w: record the committed delivery permit: %w", ErrUnacknowledged, err)
	}
	return StoredAck{Sequence: stored.Sequence}, nil
}

// writeDeliveryPart stores msg once on watch's connection and returns the stream's acknowledgement.
// A refused expected sequence answers ErrDeliveryPermitLost.
func (c *Client) writeDeliveryPart(ctx context.Context, watch connWatch, msg *nats.Msg) (nats.PubAck, error) {
	reply, err := c.requestConfirmedOn(ctx, watch, msg, false, 0)
	if err != nil {
		return nats.PubAck{}, err
	}
	return parseDeliveryPartAck(reply.Data)
}

func parseDeliveryPartAck(data []byte) (nats.PubAck, error) {
	var reply struct {
		nats.PubAck
		Error *nats.APIError `json:"error"`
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
	if reply.Stream != Stream || reply.Sequence == 0 {
		return nats.PubAck{}, fmt.Errorf("%w: the broker did not confirm a write of a delivery permit", ErrUnacknowledged)
	}
	return reply.PubAck, nil
}

// writeDeliveryEffect stores effect under the seal at sequence seal on permitSubject. An effect that
// keeps its own sequence condition fence (ownFence) holds to the seal through the stream's last
// sequence: the seal's own sequence first, then after each refusal the stream's last sequence that
// ownFenceFrontier reads while the seal and the fence still hold.
func (c *Client) writeDeliveryEffect(ctx context.Context, watch connWatch, effect *nats.Msg, permitSubject string, seal uint64, ownFence bool, fence deliveryPermitFence) (nats.PubAck, error) {
	if !ownFence {
		underSeal(effect.Header, permitSubject, seal)
		return c.writeDeliveryEffectOnce(ctx, watch, effect)
	}
	last := seal
	for write := 1; ; write++ {
		ownFenceUnderSeal(effect.Header, permitSubject, seal, last)
		stored, err := c.writeDeliveryEffectOnce(ctx, watch, effect)
		if !errors.Is(err, ErrDeliveryPermitLost) || write == ownFenceWrites {
			return stored, err
		}
		if last, err = c.ownFenceFrontier(ctx, permitSubject, seal, fence); err != nil {
			return nats.PubAck{}, err
		}
	}
}

func (c *Client) writeDeliveryEffectOnce(ctx context.Context, watch connWatch, effect *nats.Msg) (nats.PubAck, error) {
	reply, err := c.requestConfirmedOn(ctx, watch, effect, false, 0)
	if err != nil {
		return nats.PubAck{}, unacknowledged(err, !RequestUnsent(err) && !errors.Is(err, ErrUnsent))
	}
	// The stream's answer is final: an error in it means that the stream did not store the effect.
	return parseDeliveryPartAck(reply.Data)
}

// ownFenceFrontier reads the stream's last sequence for the next write of an effect that keeps its
// own sequence condition fence, under the seal at sequence seal on permitSubject. It reads that
// sequence first, so a seal that is still permitSubject's last record afterwards was its last record
// at that sequence too. A seal that is no longer last, or a fence that no longer holds, answers
// ErrDeliveryPermitLost: no later write of the effect can be stored.
func (c *Client) ownFenceFrontier(ctx context.Context, permitSubject string, seal uint64, fence deliveryPermitFence) (uint64, error) {
	state, err := c.NotificationStreamInfo(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the stream's last sequence for the effect: %w", err)
	}
	at, err := c.LastStoredSequence(ctx, permitSubject)
	if err != nil {
		return 0, fmt.Errorf("read the delivery permit's last record: %w", err)
	}
	if at != seal {
		return 0, fmt.Errorf("%w: the seal at %d is no longer the last record of %s", ErrDeliveryPermitLost, seal, permitSubject)
	}
	expected, err := strconv.ParseUint(fence.sequence, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("the effect's sequence condition %q is no sequence: %w", fence.sequence, err)
	}
	if at, err = c.LastStoredSequence(ctx, fence.subject); err != nil {
		return 0, fmt.Errorf("read the last sequence of %s: %w", fence.subject, err)
	}
	if at != expected {
		return 0, fmt.Errorf("%w: %s is at %d, not at the effect's condition %d", ErrDeliveryPermitLost, fence.subject, at, expected)
	}
	return max(state.LastSeq, seal), nil
}

// markDelivery stores the duplicate marker on subject for permit. A marker whose permit ended
// canceled holds no effect, and permit's marker replaces it. A marker whose permit has no verdict
// yet answers ErrAutomaticDeliveryNotStarted with ErrDeliveryPermitLost: permit sent nothing, and
// the caller waits for that verdict, which voidMarker gives once no writer of the marker runs. Any
// other marker answers ErrDeliveryPermitLost: the caller reads the effect that it marks
// (markedEffect).
func (c *Client) markDelivery(ctx context.Context, watch connWatch, subject string, permit DeliveryPermit) error {
	expected := uint64(0)
	for {
		_, err := c.writeDeliveryPart(ctx, watch, &nats.Msg{Subject: subject, Data: []byte(permit.ID), Header: expectLastSubjectSequence(expected)})
		if !errors.Is(err, ErrDeliveryPermitLost) {
			return err
		}
		void, at, readErr := c.voidMarker(ctx, subject, permit)
		if errors.Is(readErr, errPermitUnsettled) {
			return fmt.Errorf("%w: %w: %w", ErrAutomaticDeliveryNotStarted, err, readErr)
		}
		if readErr != nil || !void || at == expected {
			return err
		}
		expected = at
	}
}

// markerPermit reads the permit that the duplicate marker names, with the sequence of its pending record.
func (c *Client) markerPermit(ctx context.Context, marker StoredMessage) (DeliveryPermit, error) {
	id := string(marker.Data)
	if !ConcreteSubject(id) || bytes.ContainsRune(marker.Data, '.') {
		return DeliveryPermit{}, errors.New("the duplicate marker names no valid delivery permit")
	}
	pending, err := c.NextStoredMessage(ctx, ControllerDeliveryPermits+id, 0)
	if err != nil {
		return DeliveryPermit{}, err
	}
	header, err := nats.DecodeHeadersMsg(pending.HeaderBlock)
	if err != nil || string(pending.Data) != string(DeliveryPermitPending) || header.Get(nats.ExpectedLastSubjSeqHdr) != "0" {
		return DeliveryPermit{}, errors.New("the duplicate marker's delivery permit has no pending record")
	}
	return DeliveryPermit{ID: id, Sequence: pending.Sequence}, nil
}

// voidMarker reports whether the last duplicate marker on subject belongs to a permit other than own
// that ended canceled, with the marker's sequence. A marker whose permit has no verdict twice
// PublishBound after the marker is resolved here: no writer of it runs any more.
func (c *Client) voidMarker(ctx context.Context, subject string, own DeliveryPermit) (bool, uint64, error) {
	marker, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return false, 0, err
	}
	owner, err := c.markerPermit(ctx, marker)
	if err != nil || owner.ID == own.ID {
		return false, 0, err
	}
	result, _, err := c.deliveryPermitVerdict(ctx, owner)
	if errors.Is(err, errPermitUnsettled) && time.Since(marker.Time) > 2*PublishBound {
		result, _, err = c.resolveDeliveryPermit(ctx, owner)
	}
	if err != nil {
		return false, 0, err
	}
	return result == DeliveryPermitCanceled, marker.Sequence, nil
}

// markedEffect returns the sequence of the effect that the duplicate marker on subject marks: that of
// the marker's permit, where it is not own and it committed. It answers nats.ErrMsgNotFound where
// subject holds no marker, and false where the marker's permit committed no effect.
func (c *Client) markedEffect(ctx context.Context, subject string, own DeliveryPermit) (uint64, bool, error) {
	marker, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return 0, false, err
	}
	owner, err := c.markerPermit(ctx, marker)
	if err != nil {
		return 0, false, err
	}
	if owner.ID == own.ID {
		return 0, false, nil
	}
	result, verdict, err := c.deliveryPermitVerdict(ctx, owner)
	if errors.Is(err, errPermitUnsettled) {
		return 0, false, nil
	}
	if err != nil || result != DeliveryPermitCommitted {
		return 0, false, err
	}
	sequence, err := committedEffectSequence(verdict)
	if err != nil {
		return 0, false, err
	}
	return sequence, true, nil
}

// committedEffectSequence reads the effect's sequence from a committed permit record.
func committedEffectSequence(committed StoredMessage) (uint64, error) {
	header, err := nats.DecodeHeadersMsg(committed.HeaderBlock)
	if err != nil {
		return 0, fmt.Errorf("%w: decode the committed delivery permit: %w", ErrUnacknowledged, err)
	}
	sequence, err := strconv.ParseUint(header.Get(deliveryEffectSequenceHeader), 10, 64)
	if err != nil || sequence == 0 || sequence >= committed.Sequence {
		return 0, fmt.Errorf("%w: the committed delivery permit names no stored effect", ErrUnacknowledged)
	}
	return sequence, nil
}

// deliveryPermitVerdict reads permit's verdict without writing. A last record that is no verdict
// answers errPermitUnsettled.
func (c *Client) deliveryPermitVerdict(ctx context.Context, permit DeliveryPermit) (DeliveryPermitResult, StoredMessage, error) {
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return "", StoredMessage{}, err
	}
	last, err := c.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return "", StoredMessage{}, ErrDeliveryPermitLost
	}
	if err != nil {
		return "", StoredMessage{}, err
	}
	if last.Sequence < permit.Sequence {
		return "", StoredMessage{}, ErrDeliveryPermitLost
	}
	switch result := DeliveryPermitResult(last.Data); {
	case last.Sequence > permit.Sequence && (result == DeliveryPermitCommitted || result == DeliveryPermitCanceled):
		return result, last, nil
	case result == DeliveryPermitPending || result == deliveryPermitSealed || result == deliveryPermitClosed:
		return "", last, errPermitUnsettled
	default:
		return "", StoredMessage{}, fmt.Errorf("%w: delivery permit %s holds no known record", ErrUnacknowledged, permit.ID)
	}
}

// ResolveDeliveryPermit cancels a pending permit or returns the outcome that won the broker race.
func (c *Client) ResolveDeliveryPermit(ctx context.Context, permit DeliveryPermit) (DeliveryPermitResult, error) {
	result, _, err := c.resolveDeliveryPermit(ctx, permit)
	return result, err
}

// resolveDeliveryPermit cancels a pending permit. Where the cancel fails it reads the permit's last
// record: a verdict is the answer; a seal it closes; after a close it looks for the effect between
// the seal and the close and records committed where it finds it, canceled where not. Each write
// holds to the record it follows, so a concurrent resolve or the permit's writer cannot record a
// second verdict.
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
	return c.settleDeliveryPermit(ctx, permit)
}

// settleDeliveryPermit records the verdict of a permit past its pending record: it closes a seal,
// then records committed where the effect is stored under the seal, canceled where not. It writes
// nothing on a permit that is still pending.
func (c *Client) settleDeliveryPermit(ctx context.Context, permit DeliveryPermit) (DeliveryPermitResult, StoredMessage, error) {
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return "", StoredMessage{}, err
	}
	for range deliveryPermitRecordWrites {
		result, last, err := c.deliveryPermitVerdict(ctx, permit)
		if err == nil {
			return result, last, nil
		}
		if !errors.Is(err, errPermitUnsettled) {
			return "", StoredMessage{}, err
		}
		if last.Sequence <= permit.Sequence {
			return "", StoredMessage{}, fmt.Errorf("%w: no final broker result for delivery permit %s", ErrUnacknowledged, permit.ID)
		}
		record, err := nats.DecodeHeadersMsg(last.HeaderBlock)
		if err != nil {
			return "", StoredMessage{}, fmt.Errorf("%w: decode delivery permit %s: %w", ErrUnacknowledged, permit.ID, err)
		}
		effectSubject := record.Get(deliveryEffectSubjectHeader)
		if !ConcreteSubject(effectSubject) {
			return "", StoredMessage{}, fmt.Errorf("%w: delivery permit %s names no effect subject", ErrUnacknowledged, permit.ID)
		}
		var next *nats.Msg
		switch DeliveryPermitResult(last.Data) {
		case deliveryPermitSealed:
			next = deliveryPermitRecord(permit, deliveryPermitClosed, last.Sequence)
			next.Header.Set(deliveryEffectSubjectHeader, effectSubject)
		case deliveryPermitClosed:
			seal, err := strconv.ParseUint(record.Get(nats.ExpectedLastSubjSeqHdr), 10, 64)
			if err != nil || seal <= permit.Sequence || seal >= last.Sequence {
				return "", StoredMessage{}, fmt.Errorf("%w: delivery permit %s closes no seal", ErrUnacknowledged, permit.ID)
			}
			effect, found, err := c.effectUnderSeal(ctx, subject, effectSubject, seal, last.Sequence)
			if err != nil {
				return "", StoredMessage{}, fmt.Errorf("%w: look for the effect of delivery permit %s: %w", ErrUnacknowledged, permit.ID, err)
			}
			next = deliveryPermitRecord(permit, DeliveryPermitCanceled, last.Sequence)
			if found {
				next = deliveryPermitCommit(permit, last.Sequence, effect)
			}
		default:
			return "", StoredMessage{}, fmt.Errorf("%w: no final broker result for delivery permit %s", ErrUnacknowledged, permit.ID)
		}
		// A write that fails leaves the record for the next read: another writer moved first, or
		// the next pass writes it again.
		_, _ = c.publishStoredRaw(ctx, next.Subject, next.Data, next.Header)
	}
	return "", StoredMessage{}, fmt.Errorf("%w: delivery permit %s has no verdict after %d records", ErrUnacknowledged, permit.ID, deliveryPermitRecordWrites)
}

// effectUnderSeal looks on effectSubject, between the seal at sequence seal on permitSubject and
// the close at sequence closed, for the one effect written under that seal. After the close no
// such effect can be stored, so what this finds is final.
func (c *Client) effectUnderSeal(ctx context.Context, permitSubject, effectSubject string, seal, closed uint64) (uint64, bool, error) {
	for from := seal + 1; from < closed; {
		stored, err := c.NextStoredMessage(ctx, effectSubject, from)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		if stored.Sequence >= closed {
			return 0, false, nil
		}
		if storedUnderSeal(stored, permitSubject, seal) {
			return stored.Sequence, true, nil
		}
		from = stored.Sequence + 1
	}
	return 0, false, nil
}
