package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const ControllerDeliveryReturnArchitectOperation = "return-architect"

const ControllerDeliveryAcceptArchitectOperation = "accept-architect"

// ControllerDeliveryArchitectDispositionOperation reads an exact copy's durable intake outcome.
const ControllerDeliveryArchitectDispositionOperation = "architect-disposition"

// ControllerArchitectReturnRequest identifies the old delivery by its broker coordinates.
type ControllerArchitectReturnRequest struct {
	SessionID     string `json:"session_id"`
	StreamID      string `json:"stream_id,omitempty"`
	Sequence      uint64 `json:"sequence,omitempty"`
	Handover      bool   `json:"handover,omitempty"`
	MessageID     string `json:"message_id,omitempty"`
	PrivacyDenied bool   `json:"privacy_denied,omitempty"`
}

// ControllerArchitectReturnAnswer confirms that Dispatch owns the returned copy.
type ControllerArchitectReturnAnswer struct {
	Recorded bool `json:"recorded"`
}

// ControllerArchitectDispositionAnswer reports whether an exact architect copy already settled.
type ControllerArchitectDispositionAnswer struct {
	Returned bool `json:"returned"`
	Accepted bool `json:"accepted"`
}

// ControllerArchitectCopy identifies an exact guarded broker effect and its permit.
type ControllerArchitectCopy struct {
	EventID        int64
	Subject        string
	Epoch          uint64
	EpochMissing   bool
	MessageID      string
	PermitID       string
	PermitSequence uint64
}

// ReadControllerArchitectCopy verifies an architect copy and the witnesses stored with it.
func (c *Client) ReadControllerArchitectCopy(ctx context.Context, request ControllerArchitectReturnRequest) (ControllerArchitectCopy, error) {
	var proof ControllerArchitectCopy
	if request.SessionID == "" || strings.Contains(request.SessionID, ".") || !ConcreteSubject(request.SessionID) ||
		request.StreamID == "" || len(request.StreamID) > 128 || request.Sequence < 3 || request.Sequence > math.MaxInt64 {
		return proof, errors.New("invalid architect return coordinates")
	}
	stream, err := c.StreamID(ctx)
	if err != nil {
		return proof, fmt.Errorf("read the architect copy's stream: %w", err)
	}
	if stream != request.StreamID {
		return proof, errors.New("the architect copy belongs to another broker stream")
	}
	agent := contracts.LegacyAgentSubject(request.SessionID)
	stored, err := c.StoredCopyAt(ctx, request.Sequence, agent, native.DispatchAgentPrefix+"*."+request.SessionID)
	if err != nil {
		return proof, fmt.Errorf("read the architect copy: %w", err)
	}
	subject := stored.Subject
	if stored.Sequence != request.Sequence || (subject != agent && !contracts.DispatchFormFor(subject, request.SessionID)) || stored.MsgID == "" {
		return proof, errors.New("the requested sequence does not identify an architect copy on the recipient's subject")
	}
	if (request.Handover || request.MessageID != "") && request.MessageID != stored.MsgID {
		return proof, errors.New("the requested architect message ID differs from the stored copy")
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return proof, fmt.Errorf("decode the architect copy: %w", err)
	}
	eventID, guarded := ControllerArchitectEventID(subject, item)
	if !guarded {
		return proof, errors.New("the stored copy is not a guarded Dispatch architect event")
	}
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		return proof, fmt.Errorf("decode the architect copy's broker headers: %w", err)
	}
	epochText := header.Get(ControllerDeliveryEpochHeader)
	missingEpoch := epochText == ""
	if missingEpoch {
		separator := strings.LastIndex(stored.MsgID, ":epoch:")
		if separator <= 0 {
			return proof, errors.New("the architect copy has no delivery epoch in its headers or message ID")
		}
		epochText = stored.MsgID[separator+len(":epoch:"):]
		header.Set(ControllerDeliveryEpochHeader, epochText)
	}
	epoch, err := strconv.ParseUint(epochText, 10, 64)
	if err != nil || epoch == 0 || epoch > math.MaxInt64 || strconv.FormatUint(epoch, 10) != epochText || header.Get(nats.MsgIdHdr) != stored.MsgID {
		return proof, errors.New("the architect copy has no valid delivery epoch or message ID")
	}
	duplicate := automaticDeliveryDuplicate(request.SessionID, nats.Msg{Subject: subject, Header: header})
	witness, err := c.NextStoredMessage(ctx, duplicate, request.Sequence-1)
	if err != nil {
		return proof, fmt.Errorf("read the architect copy's duplicate witness: %w", err)
	}
	if witness.Sequence != request.Sequence-1 {
		return proof, errors.New("the architect copy's duplicate witness is missing")
	}
	permitID := string(witness.Data)
	if !ConcreteSubject(permitID) || strings.Contains(permitID, ".") {
		return proof, errors.New("the architect copy's witness contains an invalid permit")
	}
	witnessHeader, err := nats.DecodeHeadersMsg(witness.HeaderBlock)
	if err != nil {
		return proof, fmt.Errorf("decode the architect copy's duplicate witness: %w", err)
	}
	if header.Get(batchID) != permitID || header.Get(batchSequence) != "3" || header.Get(batchCommit) != "1" ||
		witnessHeader.Get(batchID) != permitID || witnessHeader.Get(batchSequence) != "2" {
		return proof, errors.New("the architect copy and its duplicate witness do not belong to the same commit")
	}
	permit, err := c.NextStoredMessage(ctx, ControllerDeliveryPermits+permitID, request.Sequence-2)
	if err != nil {
		return proof, fmt.Errorf("read the architect copy's committed permit: %w", err)
	}
	if permit.Sequence != request.Sequence-2 || string(permit.Data) != string(DeliveryPermitCommitted) {
		return proof, errors.New("the architect copy's committed permit is missing")
	}
	permitHeader, err := nats.DecodeHeadersMsg(permit.HeaderBlock)
	if err != nil {
		return proof, fmt.Errorf("decode the architect copy's committed permit: %w", err)
	}
	permitSequence, err := strconv.ParseUint(permitHeader.Get(nats.ExpectedLastSubjSeqHdr), 10, 64)
	if err != nil || permitSequence == 0 || permitSequence >= permit.Sequence ||
		permitHeader.Get(batchID) != permitID || permitHeader.Get(batchSequence) != "1" {
		return proof, errors.New("the architect copy's committed permit has no valid reservation")
	}
	stream, err = c.StreamID(ctx)
	if err != nil || stream != request.StreamID {
		return proof, errors.New("the broker stream changed while verifying the architect copy")
	}
	return ControllerArchitectCopy{
		EventID: eventID, Subject: subject, Epoch: epoch, EpochMissing: missingEpoch, MessageID: stored.MsgID,
		PermitID: permitID, PermitSequence: permitSequence,
	}, nil
}

// ControllerArchitectEventID identifies a guarded Dispatch architect envelope on its recipient's subject.
func ControllerArchitectEventID(subject string, item contracts.Envelope) (int64, bool) {
	topic, _ := sessionCopyOn(subject)
	eventID, err := strconv.ParseInt(item.SourceEventID, 10, 64)
	return eventID, err == nil && eventID > 0 && strconv.FormatInt(eventID, 10) == item.SourceEventID &&
		item.Source == "dispatch" && item.EventID == "dispatch-"+item.SourceEventID &&
		item.ControllerDelivery == ControllerDeliveryArchitect && item.Topic == topic
}

func sessionCopyOn(subject string) (topic, idSubject string) {
	if project, session, ok := native.ParseDispatchAgentSubject(subject); ok {
		if form, topic, err := contracts.DispatchSessionCopyNames(project, session); err == nil && form == subject {
			return topic, contracts.LegacyAgentSubject(session)
		}
	}
	return subject, subject
}
