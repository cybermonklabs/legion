package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/roleframe"
)

func (m *sessionRelays) resolveCICopy(ctx context.Context, sessionID string, msg bus.SessionMessage) (bus.SessionMessage, frameVerdict, error) {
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
		if proof.Presence == bus.SequenceAbsent || errors.Is(proof.Err, bus.ErrNewerStreamLacksSequence) {
			return msg, absent, nil
		}
		return msg, absent, fmt.Errorf("CI copy sequence %d remains unresolved after exact GET not-found: %w",
			reference.RawSequence, errors.Join(err, proof.Err))
	}
	if errors.Is(err, nats.ErrStreamNotFound) {
		return msg, absent, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	}
	if err != nil {
		return msg, absent, err
	}
	envelope, err = roleframe.DecodeEnvelope(raw.Data)
	if err != nil || raw.Subject != subject || raw.Sequence != reference.RawSequence || raw.Time.After(msg.StoredAt) ||
		envelope.Source != "github" || envelope.Topic != subject ||
		envelope.SourceEventID != reference.DeliveryGUID || envelope.DedupeKey != contracts.GithubCICopyDedupeKey(reference.DeliveryGUID) {
		return msg, absent, nil
	}
	if judged := judgeSource(m.cfg, canonical, canonical, raw.Data); judged.reason != "" {
		return msg, frameFailsSourceRule(judged), nil
	}
	repo, named, err := ciFrameRepository([]byte(envelope.Payload))
	if err != nil || !named || !strings.EqualFold(repo, reference.Repository.FullName) {
		return msg, absent, nil
	}
	envelope.Topic = msg.Subject
	msg.Data, err = json.Marshal(envelope)
	if err != nil {
		return msg, absent, err
	}
	checked, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	if refusal != "" {
		return msg, absent, fmt.Errorf("resolved CI frame: %s", refusal)
	}
	switch m.edgeCheckedWithholds(sessionID, msg, checked).action {
	case framePass:
		return msg, framePasses(), nil
	case frameDrop:
		return msg, absent, nil
	default:
		return msg, absent, errors.New("the session's repository permission could not be confirmed for the resolved CI copy")
	}
}
