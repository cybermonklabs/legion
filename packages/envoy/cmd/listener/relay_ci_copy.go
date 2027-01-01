package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/nats-io/nats.go"
)

func (m *sessionRelays) resolveCICopy(ctx context.Context, run *relayRun, streamID string, msg bus.SessionMessage) (bus.SessionMessage, frameVerdict, error) {
	absent := frameDrops("ci_copy_absent")
	canonical := m.cfg.repositoryRenames.CanonicalTopic(msg.Subject)
	subject := contracts.GitHubCICopyReferenceStreamSubject(canonical)
	if subject == "" {
		return msg, framePasses(), nil
	}
	envelope, err := roleframe.DecodeEnvelope(msg.Data)
	if err != nil || envelope.Source != "envoy" {
		return msg, framePasses(), nil
	}
	if envelope.Topic != msg.Subject {
		return msg, absent, nil
	}
	envelope.Topic = canonical
	reference, ok := contracts.DecodeGitHubCICopyReference(canonical, envelope)
	if !ok {
		return msg, absent, nil
	}
	call, cancel := context.WithTimeout(ctx, relayRestartCallBudget())
	defer cancel()
	body, err := m.storedCICopy(call, subject, reference, msg.StoredAt)
	if err != nil {
		return msg, absent, err
	}
	var copied contracts.Envelope
	stored := body != nil
	if stored {
		if judged := judgeSource(m.cfg, canonical, canonical, body); judged.reason != "" {
			return msg, frameFailsSourceRule(judged), nil
		}
		copied, err = roleframe.DecodeEnvelope(body)
		stored = err == nil && copied.Source == "github" && copied.Topic == subject &&
			copied.SourceEventID == reference.DeliveryGUID && copied.DedupeKey == contracts.GithubCICopyDedupeKey(reference.DeliveryGUID)
	}
	if !stored {
		comes, err := m.receiptComes(call, run, streamID, ciReceiptOf(canonical, reference, msg.StreamSeq))
		if comes || err != nil {
			return msg, absent, err
		}
		copied = contracts.GitHubCICopyWithoutBody(envelope, reference)
	}
	repo, named, err := copyrules.CIRepository([]byte(copied.Payload))
	if err != nil || !named || !strings.EqualFold(repo, reference.Repository.FullName) {
		return msg, absent, nil
	}
	copied.Topic = msg.Subject
	msg.Data, err = json.Marshal(copied)
	if err != nil {
		return msg, absent, err
	}
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	if refusal != "" {
		return msg, absent, fmt.Errorf("resolved CI frame: %s", refusal)
	}
	switch m.withholds(run.sessionID, streamID, msg, checked).action {
	case framePass:
		return msg, framePasses(), nil
	case frameDrop:
		return msg, absent, nil
	default:
		return msg, absent, errors.New("the session's repository permission could not be confirmed for the resolved CI copy")
	}
}

// storedCICopy is the body that the copy stream holds at the place that reference, stored at referredAt, names, and nil
// where it holds none.
func (m *sessionRelays) storedCICopy(ctx context.Context, subject string, reference contracts.GitHubCIReceipt, referredAt time.Time) ([]byte, error) {
	raw, _, err := bus.BoundedOnConnection(ctx, m.cfg.client, func() (*nats.RawStreamMsg, error) {
		return m.cfg.client.JS().GetMsg(cievidence.CopiesStream, reference.RawSequence, nats.Context(ctx))
	})
	eventline.APIError("sessionRelays.resolveCICopy", "STREAM.MSG.GET", err)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		proof := m.cfg.client.ReadSequencePresence(ctx, cievidence.CopiesStream, bus.SequenceBinding{Epoch: reference.RawEpoch},
			[]bus.SequenceTarget{{Sequence: reference.RawSequence}})[0]
		if proof.Presence != bus.SequenceAbsent && !errors.Is(proof.Err, bus.ErrNewerStreamLacksSequence) {
			return nil, fmt.Errorf("CI copy sequence %d remains unresolved after exact GET not-found: %w",
				reference.RawSequence, errors.Join(err, proof.Err))
		}
		return nil, nil
	case errors.Is(err, nats.ErrStreamNotFound):
		return nil, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	case err != nil:
		return nil, err
	}
	// A sequence can be reused after the copy stream is recreated.
	if raw.Subject != subject || raw.Sequence != reference.RawSequence || raw.Time.After(referredAt) {
		return nil, nil
	}
	return raw.Data, nil
}

// receiptStands reports whether the session is sent receipt, the one of a CI copy, and so needs no copy without its body.
// Only the session's record says since when it follows the receipt. Where the listener holds none, the receipt can be
// older than that follow, so it does not stand: the session can then be sent both, and never neither.
func (m *sessionRelays) receiptStands(run *relayRun, streamID string, receipt bus.StoredMessage) bool {
	if receipt.Subject == "" || !slices.ContainsFunc(run.filter, func(filter string) bool { return bus.SubjectContains(filter, receipt.Subject) }) {
		return false
	}
	record, held := m.cfg.known.Get(run.sessionID)
	return held && expiryReachOf(record).receiptStands(streamID, receipt)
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
