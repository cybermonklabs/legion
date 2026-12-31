package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cicopy"
	"github.com/sjawhar/envoy/internal/contracts"
)

func (m *sessionRelays) resolveCICopy(ctx context.Context, sessionID string, msg bus.SessionMessage) (bus.SessionMessage, bool, error) {
	canonical := m.cfg.repositoryRenames.CanonicalTopic(msg.Subject)
	if contracts.GitHubCICopyReferenceStreamSubject(canonical) == "" {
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
	if errors.Is(err, nats.ErrMsgNotFound) {
		return msg, false, nil
	}
	if errors.Is(err, nats.ErrStreamNotFound) {
		return msg, false, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	}
	if err != nil {
		return msg, false, err
	}
	event, ok := cicopy.Event(reference, canonical, msg.StoredAt, bus.StreamValue{Subject: raw.Subject, Seq: raw.Sequence, Data: raw.Data, StoredAt: raw.Time})
	if !ok {
		return msg, false, nil
	}
	event.Topic = msg.Subject
	msg.Data, err = json.Marshal(event)
	if err != nil {
		return msg, false, err
	}
	switch m.edgeWithholds(sessionID, msg).action {
	case framePass:
		return msg, true, nil
	case frameDrop:
		return msg, false, nil
	default:
		return msg, false, errors.New("the session's repository permission could not be confirmed for the resolved CI copy")
	}
}
