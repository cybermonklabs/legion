package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func (m *sessionRelays) resolveCICopy(ctx context.Context, run *relayRun, streamID string, msg bus.SessionMessage) (bus.SessionMessage, bool, error) {
	canonical := m.cfg.repositoryRenames.CanonicalTopic(msg.Subject)
	subject := contracts.GitHubCICopyReferenceStreamSubject(canonical)
	if subject == "" {
		return msg, true, nil
	}
	var envelope contracts.Envelope
	if json.Unmarshal(msg.Data, &envelope) != nil || envelope.Source != "envoy" {
		return msg, true, nil
	}
	if envelope.Topic != msg.Subject {
		return msg, false, nil
	}
	envelope.Topic = canonical
	reference, ok := contracts.DecodeGitHubCICopyReference(canonical, envelope)
	if !ok {
		return msg, false, nil
	}
	call, cancel := context.WithTimeout(ctx, relayRestartCallBudget())
	defer cancel()
	raw, _, err := bus.BoundedOnConnection(call, m.cfg.client, func() (*nats.RawStreamMsg, error) {
		return m.cfg.client.JS().GetMsg(cievidence.CopiesStream, reference.RawSequence, nats.Context(call))
	})
	eventline.APIError("sessionRelays.resolveCICopy", "STREAM.MSG.GET", err)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return msg, false, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	}
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return msg, false, err
	}
	var copied contracts.Envelope
	// A sequence can be reused after the copy stream is recreated.
	stored := err == nil && raw.Subject == subject && raw.Sequence == reference.RawSequence && !raw.Time.After(msg.StoredAt) &&
		json.Unmarshal(raw.Data, &copied) == nil && copied.Source == "github" && copied.Topic == subject &&
		copied.SourceEventID == reference.DeliveryGUID && copied.DedupeKey == contracts.GithubCICopyDedupeKey(reference.DeliveryGUID)
	if !stored {
		if m.receiptStands(run, streamID, bus.StoredMessage{Subject: msg.Subject, Sequence: msg.StreamSeq, Data: msg.Data}) {
			return msg, false, nil
		}
		copied = contracts.GitHubCICopyWithoutBody(envelope, reference)
	}
	repo, named, err := ciFrameRepository([]byte(copied.Payload))
	if err != nil || !named || !strings.EqualFold(repo, reference.Repository.FullName) {
		return msg, false, nil
	}
	copied.Topic = msg.Subject
	msg.Data, err = json.Marshal(copied)
	if err != nil {
		return msg, false, err
	}
	switch m.edgeWithholds(run.sessionID, msg).action {
	case framePass:
		return msg, true, nil
	case frameDrop:
		return msg, false, nil
	default:
		return msg, false, errors.New("the session's repository permission could not be confirmed for the resolved CI copy")
	}
}

// receiptStands reports whether stored is a CI copy's reference and the session is sent the receipt behind it, and so
// needs no copy without its body.
func (m *sessionRelays) receiptStands(run *relayRun, streamID string, stored bus.StoredMessage) bool {
	receipt := m.expiryReceiptSubject(stored)
	if receipt == "" || !slices.ContainsFunc(run.filter, func(filter string) bool { return bus.SubjectContains(filter, receipt) }) {
		return false
	}
	record, held := m.cfg.known.Get(run.sessionID)
	return !held || expiryReachOf(record).receiptStands(streamID, receipt, stored.Sequence)
}
