package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// HistoricalMailReplacement adds only the deliberate marker and changes the mailbox when required.
// All non-transport fields, including extensions an older decoder does not know, are carried over.
func HistoricalMailReplacement(subject string, data, headerBlock []byte) (nats.Msg, error) {
	replacement, err := historicalMailReplacementData(subject, data)
	if err != nil {
		return nats.Msg{}, err
	}
	item, err := listenerwire.DecodeDeliveryEnvelope(replacement)
	if err != nil || item.Source != "dispatch" || item.Topic != subject || item.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
		return nats.Msg{}, errors.New("the retained envelope cannot be delivered as Dispatch mail")
	}
	if _, direct := HistoricalDirectMailboxSession(subject); !direct || !StreamCaptures(subject) {
		return nats.Msg{}, errors.New("the destination has no direct notification mailbox")
	}
	header, err := historicalMailContentHeaders(headerBlock)
	if err != nil {
		return nats.Msg{}, errors.New("the retained historical header block is unreadable")
	}
	return nats.Msg{Subject: subject, Data: replacement, Header: header}, nil
}

func historicalMailReplacementData(topic string, data []byte) ([]byte, error) {
	var packet map[string]json.RawMessage
	if err := json.Unmarshal(data, &packet); err != nil || packet == nil {
		return nil, errors.New("the retained historical envelope is unreadable")
	}
	for name := range packet {
		if strings.EqualFold(name, "controller_delivery") || strings.EqualFold(name, "dispatch_deliberate") || strings.EqualFold(name, "topic") {
			delete(packet, name)
		}
	}
	packet["dispatch_deliberate"] = json.RawMessage(`true`)
	packet["topic"], _ = json.Marshal(topic)
	replacement, err := json.Marshal(packet)
	if err != nil {
		return nil, errors.New("the retained historical envelope cannot be preserved")
	}
	return replacement, nil
}

func historicalMailContentHeaders(block []byte) (nats.Header, error) {
	if len(block) == 0 {
		return nats.Header{}, nil
	}
	header, err := nats.DecodeHeadersMsg(block)
	if err != nil {
		return nil, err
	}
	for key := range header {
		if strings.HasPrefix(strings.ToLower(key), "nats-") || strings.EqualFold(key, ControllerDeliveryEpochHeader) {
			delete(header, key)
		}
	}
	return header, nil
}

// ReadHistoricalMailHandover verifies a retained controller handover between two named mailboxes.
func (c *Client) ReadHistoricalMailHandover(ctx context.Context, role, previous, successor string) (uint64, error) {
	if _, controller := ControllerNoticeLane(role); !controller {
		return 0, ErrHistoricalMailCoordinates
	}
	subject := HandoverSubject(role, previous, successor)
	if !ConcreteSubject(subject) {
		return 0, ErrHistoricalMailCoordinates
	}
	stored, err := c.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, ErrHistoricalMailCoordinates
	}
	if err != nil {
		return 0, err
	}
	var record TakeoverRecord
	if stored.Subject != subject || stored.Sequence == 0 || json.Unmarshal(stored.Data, &record) != nil ||
		(record.Role != "" && record.Role != role) || (record.Previous != "" && record.Previous != previous) || record.ClaimedAt <= 0 {
		return 0, ErrHistoricalMailCoordinates
	}
	return stored.Sequence, nil
}

// CommitHistoricalMail commits the effect under the original permit only while the permit is pending.
// The permit's seal also holds to the stream's last checked sequence, so a concurrent commit
// followed by deletion cannot let the old pending record authorize another effect.
func (c *Client) CommitHistoricalMail(ctx context.Context, stream HistoricalMailStream, permit DeliveryPermit, effect nats.Msg) error {
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return err
	}
	generation, before, err := c.readHistoricalMailStream(ctx, false)
	if err != nil {
		return err
	}
	if generation != stream || before.Last < permit.Sequence {
		return ErrDeliveryPermitLost
	}
	pending, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return err
	}
	if result := DeliveryPermitResult(pending.Data); pending.Subject == subject && pending.Sequence > permit.Sequence &&
		(result == deliveryPermitSealed || result == deliveryPermitClosed) {
		// An earlier commit ended with an unknown outcome after its seal.
		c.settleUnknownDeliveryPermit(ctx, permit)
		return ErrDeliveryPermitLost
	}
	header, err := nats.DecodeHeadersMsg(pending.HeaderBlock)
	if err != nil || pending.Subject != subject || pending.Sequence != permit.Sequence ||
		string(pending.Data) != string(DeliveryPermitPending) || header.Get(nats.ExpectedLastSubjSeqHdr) != "0" {
		return ErrDeliveryPermitLost
	}
	generation, after, err := c.readHistoricalMailStream(ctx, before.Last > permit.Sequence)
	if err != nil {
		return err
	}
	if generation != stream || after.Last != before.Last || !after.retainsHistoricalPermitTail(permit.Sequence) {
		return ErrDeliveryPermitLost
	}
	_, err = c.commitDeliveryPermitAt(ctx, permit, effect, "", nil, time.Time{}, nil, after.Last)
	if errors.Is(err, ErrUnacknowledged) {
		c.settleUnknownDeliveryPermit(ctx, permit)
	}
	return err
}

// settleUnknownDeliveryPermit records the verdict of a commit whose outcome is unknown after its
// seal, so that a read finds the permit committed exactly where its effect is stored. It has a
// bound of its own, since the commit may have spent the caller's.
func (c *Client) settleUnknownDeliveryPermit(ctx context.Context, permit DeliveryPermit) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*PublishBound)
	defer cancel()
	_, _, _ = c.settleDeliveryPermit(record, permit)
}

// SettledHistoricalPermitCanceled settles permit where an earlier commit left it past its pending
// record with no verdict, and reports whether its verdict is canceled: then no effect of it is
// stored, and none can be. A pending permit is not canceled, and the check writes nothing on it.
func (c *Client) SettledHistoricalPermitCanceled(ctx context.Context, permit DeliveryPermit) (bool, error) {
	result, last, err := c.deliveryPermitVerdict(ctx, permit)
	if errors.Is(err, errPermitUnsettled) {
		if last.Sequence <= permit.Sequence {
			return false, nil
		}
		result, _, err = c.settleDeliveryPermit(ctx, permit)
	}
	if err != nil {
		return false, err
	}
	return result == DeliveryPermitCanceled, nil
}

func (state historicalMailStreamState) retainsHistoricalPermitTail(permit uint64) bool {
	if state.First == 0 || state.First > permit || state.Last < permit || state.Messages == 0 {
		return false
	}
	if state.Last == permit {
		return true
	}
	span := state.Last - state.First + 1
	if state.Messages > span || uint64(len(state.Deleted)) != span-state.Messages {
		return false
	}
	return !slices.ContainsFunc(state.Deleted, func(sequence uint64) bool { return sequence >= permit })
}

// ReadCommittedHistoricalMail proves that the saved attempt's exact effect committed with its permit.
func (c *Client) ReadCommittedHistoricalMail(ctx context.Context, stream HistoricalMailStream, permit DeliveryPermit, effect nats.Msg) (uint64, error) {
	if err := c.CheckHistoricalMailStream(ctx, stream); err != nil {
		return 0, err
	}
	subject, err := deliveryPermitSubject(permit)
	if err != nil {
		return 0, err
	}
	witness, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return 0, err
	}
	if witness.Subject != subject || witness.Sequence <= permit.Sequence || string(witness.Data) != string(DeliveryPermitCommitted) {
		return 0, ErrDeliveryPermitLost
	}
	sequence, err := committedEffectSequence(witness)
	if err != nil {
		return 0, ErrDeliveryPermitLost
	}
	stored, err := c.StoredCopyAt(ctx, sequence)
	if err != nil {
		return 0, err
	}
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		return 0, ErrDeliveryPermitLost
	}
	sealSequence, err := strconv.ParseUint(header.Get(nats.ExpectedLastSubjSeqHdr), 10, 64)
	if err != nil || stored.Subject != effect.Subject || !bytes.Equal(stored.Data, effect.Data) ||
		header.Get(expectedLastSubjectSequenceSubject) != subject || header.Get(ControllerDeliveryEpochHeader) != "" ||
		sealSequence <= permit.Sequence || sealSequence >= stored.Sequence {
		return 0, ErrDeliveryPermitLost
	}
	seal, err := c.NextStoredMessage(ctx, subject, sealSequence)
	if err != nil {
		return 0, err
	}
	sealHeader, err := nats.DecodeHeadersMsg(seal.HeaderBlock)
	if err != nil || seal.Sequence != sealSequence || string(seal.Data) != string(deliveryPermitSealed) ||
		sealHeader.Get(nats.ExpectedLastSeqHdr) != strconv.FormatUint(seal.Sequence-1, 10) {
		return 0, ErrDeliveryPermitLost
	}
	// The seal held to the stream's last sequence, so it follows the pending record directly on
	// the permit's subject where nothing came between them.
	if first, err := c.NextStoredMessage(ctx, subject, permit.Sequence+1); err != nil || first.Sequence != seal.Sequence {
		return 0, ErrDeliveryPermitLost
	}
	content, err := historicalMailContentHeaders(stored.HeaderBlock)
	if err != nil || !maps.EqualFunc(content, effect.Header, slices.Equal[[]string]) {
		return 0, ErrDeliveryPermitLost
	}
	if err := c.CheckHistoricalMailStream(ctx, stream); err != nil {
		return 0, err
	}
	return stored.Sequence, nil
}
