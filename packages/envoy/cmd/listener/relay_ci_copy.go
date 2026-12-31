package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/roleframe"
)

func (m *sessionRelays) resolveCICopy(ctx context.Context, run *relayRun, streamID string, msg bus.SessionMessage) (bus.SessionMessage, bool, error) {
	canonical := m.cfg.repositoryRenames.CanonicalTopic(msg.Subject)
	subject := contracts.GitHubCICopyReferenceStreamSubject(canonical)
	if subject == "" {
		return msg, true, nil
	}
	envelope, err := roleframe.DecodeEnvelope(msg.Data)
	if err != nil || envelope.Source != "envoy" {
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
	copied, stored, err := m.storedCICopy(call, subject, reference, msg.StoredAt)
	if err != nil {
		return msg, false, err
	}
	if !stored {
		comes, err := m.receiptComes(call, run, streamID, ciReceiptOf(canonical, reference, msg.StreamSeq))
		if comes || err != nil {
			return msg, false, err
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
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	if refusal != "" {
		return msg, false, fmt.Errorf("resolved CI frame: %s", refusal)
	}
	switch m.edgeCheckedWithholds(run.sessionID, msg, checked).action {
	case framePass:
		return msg, true, nil
	case frameDrop:
		return msg, false, nil
	default:
		return msg, false, errors.New("the session's repository permission could not be confirmed for the resolved CI copy")
	}
}

// storedCICopy is the copy that reference, stored at referredAt, stands for, and whether the copy stream still holds it.
func (m *sessionRelays) storedCICopy(ctx context.Context, subject string, reference contracts.GitHubCIReceipt, referredAt time.Time) (copied contracts.Envelope, stored bool, err error) {
	if selectedControl == "unproven-copy-counts-as-gone" {
		return m.storedCICopyControlUnprovenCopyCountsAsGone(ctx, subject, reference, referredAt)
	}
	raw, _, err := bus.BoundedOnConnection(ctx, m.cfg.client, func() (*nats.RawStreamMsg, error) {
		return m.cfg.client.JS().GetMsg(cievidence.CopiesStream, reference.RawSequence, nats.Context(ctx))
	})
	eventline.APIError("sessionRelays.resolveCICopy", "STREAM.MSG.GET", err)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		proof := m.cfg.client.ReadSequencePresence(ctx, cievidence.CopiesStream, bus.SequenceBinding{Epoch: reference.RawEpoch},
			[]bus.SequenceTarget{{Sequence: reference.RawSequence}})[0]
		if proof.Presence != bus.SequenceAbsent && !errors.Is(proof.Err, bus.ErrNewerStreamLacksSequence) {
			return contracts.Envelope{}, false, fmt.Errorf("CI copy sequence %d remains unresolved after exact GET not-found: %w",
				reference.RawSequence, errors.Join(err, proof.Err))
		}
		return contracts.Envelope{}, false, nil
	case errors.Is(err, nats.ErrStreamNotFound):
		return contracts.Envelope{}, false, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	case err != nil:
		return contracts.Envelope{}, false, err
	}
	// A sequence can be reused after the copy stream is recreated.
	stored = raw.Subject == subject && raw.Sequence == reference.RawSequence && !raw.Time.After(referredAt) &&
		json.Unmarshal(raw.Data, &copied) == nil && copied.Source == "github" && copied.Topic == subject &&
		copied.SourceEventID == reference.DeliveryGUID && copied.DedupeKey == contracts.GithubCICopyDedupeKey(reference.DeliveryGUID)
	return copied, stored, nil
}

// receiptStands reports whether the session is sent receipt, the one of a CI copy, and so needs no copy without its body.
func (m *sessionRelays) receiptStands(run *relayRun, streamID string, receipt bus.StoredMessage) bool {
	if receipt.Subject == "" || !slices.ContainsFunc(run.filter, func(filter string) bool { return bus.SubjectContains(filter, receipt.Subject) }) {
		return false
	}
	record, held := m.cfg.known.Get(run.sessionID)
	return !held || expiryReachOf(record).receiptStands(streamID, receipt)
}

// receiptComes is receiptStands for a copy whose body is gone. A follow that was added after run began is in the
// consumer's filter and not yet in run's, so where only the session's record takes the receipt, the server is asked.
func (m *sessionRelays) receiptComes(ctx context.Context, run *relayRun, streamID string, receipt bus.StoredMessage) (bool, error) {
	if m.receiptStands(run, streamID, receipt) {
		return true, nil
	}
	record, held := m.cfg.known.Get(run.sessionID)
	if !held || !expiryReachOf(record).receiptStands(streamID, receipt) {
		return false, nil
	}
	info, err := m.delivery.consumers.Info(ctx, run.sessionID)
	if err != nil {
		return false, fmt.Errorf("read what the session's consumer takes: %w", err)
	}
	return slices.ContainsFunc(append(info.Config.FilterSubjects, info.Config.FilterSubject), func(filter string) bool {
		return bus.SubjectContains(filter, receipt.Subject)
	}), nil
}

func (m *sessionRelays) storedCICopyControlUnprovenCopyCountsAsGone(ctx context.Context, subject string, reference contracts.GitHubCIReceipt, referredAt time.Time) (copied contracts.Envelope, stored bool, err error) {
	raw, _, err := bus.BoundedOnConnection(ctx, m.cfg.client, func() (*nats.RawStreamMsg, error) {
		return m.cfg.client.JS().GetMsg(cievidence.CopiesStream, reference.RawSequence, nats.Context(ctx))
	})
	eventline.APIError("sessionRelays.resolveCICopy", "STREAM.MSG.GET", err)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		proof := m.cfg.client.ReadSequencePresence(ctx, cievidence.CopiesStream, bus.SequenceBinding{Epoch: reference.RawEpoch},
			[]bus.SequenceTarget{{Sequence: reference.RawSequence}})[0]
		if false && proof.Presence != bus.SequenceAbsent && !errors.Is(proof.Err, bus.ErrNewerStreamLacksSequence) {
			return contracts.Envelope{}, false, fmt.Errorf("CI copy sequence %d remains unresolved after exact GET not-found: %w",
				reference.RawSequence, errors.Join(err, proof.Err))
		}
		return contracts.Envelope{}, false, nil
	case errors.Is(err, nats.ErrStreamNotFound):
		return contracts.Envelope{}, false, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	case err != nil:
		return contracts.Envelope{}, false, err
	}
	// A sequence can be reused after the copy stream is recreated.
	stored = raw.Subject == subject && raw.Sequence == reference.RawSequence && !raw.Time.After(referredAt) &&
		json.Unmarshal(raw.Data, &copied) == nil && copied.Source == "github" && copied.Topic == subject &&
		copied.SourceEventID == reference.DeliveryGUID && copied.DedupeKey == contracts.GithubCICopyDedupeKey(reference.DeliveryGUID)
	return copied, stored, nil
}
