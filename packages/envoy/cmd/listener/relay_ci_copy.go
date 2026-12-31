package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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
	raw, _, err := bus.BoundedOnConnection(call, m.cfg.client, func() (*nats.RawStreamMsg, error) {
		return m.cfg.client.JS().GetMsg(cievidence.CopiesStream, reference.RawSequence, nats.Context(call))
	})
	eventline.APIError("sessionRelays.resolveCICopy", "STREAM.MSG.GET", err)
	if errors.Is(err, nats.ErrMsgNotFound) {
		proof := m.cfg.client.ReadSequencePresence(call, cievidence.CopiesStream, bus.SequenceBinding{Epoch: reference.RawEpoch},
			[]bus.SequenceTarget{{Sequence: reference.RawSequence}})[0]
		if proof.Presence != bus.SequenceAbsent && !errors.Is(proof.Err, bus.ErrNewerStreamLacksSequence) {
			return msg, absent, fmt.Errorf("CI copy sequence %d remains unresolved after exact GET not-found: %w",
				reference.RawSequence, errors.Join(err, proof.Err))
		}
	}
	if errors.Is(err, nats.ErrStreamNotFound) {
		return msg, absent, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	}
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return msg, absent, err
	}
	var copied contracts.Envelope
	// A sequence can be reused after the copy stream is recreated.
	stored := err == nil && raw.Subject == subject && raw.Sequence == reference.RawSequence && !raw.Time.After(msg.StoredAt)
	if stored {
		if judged := judgeSource(m.cfg, canonical, canonical, raw.Data); judged.reason != "" {
			return msg, frameFailsSourceRule(judged), nil
		}
		copied, err = roleframe.DecodeEnvelope(raw.Data)
		stored = err == nil && copied.Source == "github" && copied.Topic == subject &&
			copied.SourceEventID == reference.DeliveryGUID && copied.DedupeKey == contracts.GithubCICopyDedupeKey(reference.DeliveryGUID)
	}
	if !stored {
		if m.receiptStands(run, streamID, contracts.GitHubCICopyReceiptSubject(canonical), msg.StreamSeq) {
			return msg, absent, nil
		}
		copied = contracts.GitHubCICopyWithoutBody(envelope, reference)
	}
	repo, named, err := ciFrameRepository([]byte(copied.Payload))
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
	switch m.edgeCheckedWithholds(run.sessionID, msg, checked).action {
	case framePass:
		return msg, framePasses(), nil
	case frameDrop:
		return msg, absent, nil
	default:
		return msg, absent, errors.New("the session's repository permission could not be confirmed for the resolved CI copy")
	}
}

// receiptStands reports whether the session is sent the receipt, on the subject receipt, that is stored behind the CI
// copy's reference at sequence, and so needs no copy without its body.
func (m *sessionRelays) receiptStands(run *relayRun, streamID, receipt string, sequence uint64) bool {
	if receipt == "" || !slices.ContainsFunc(run.filter, func(filter string) bool { return bus.SubjectContains(filter, receipt) }) {
		return false
	}
	record, held := m.cfg.known.Get(run.sessionID)
	return !held || expiryReachOf(record).receiptStands(streamID, receipt, sequence)
}
