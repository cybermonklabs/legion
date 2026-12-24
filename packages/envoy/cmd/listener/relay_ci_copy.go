package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func (m *sessionRelays) resolveCICopy(ctx context.Context, sessionID string, msg bus.SessionMessage) (bus.SessionMessage, bool, error) {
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
	if errors.Is(err, nats.ErrMsgNotFound) {
		return msg, false, nil
	}
	if errors.Is(err, nats.ErrStreamNotFound) {
		return msg, false, bus.MissingStore(cievidence.CopiesStream, m.cfg.client.StreamsOperatorMade(), false, err)
	}
	if err != nil {
		return msg, false, err
	}
	// A sequence can be reused after the copy stream is recreated.
	if raw.Subject != subject || raw.Sequence != reference.RawSequence || raw.Time.After(msg.StoredAt) ||
		json.Unmarshal(raw.Data, &envelope) != nil || envelope.Source != "github" || envelope.Topic != subject ||
		envelope.SourceEventID != reference.DeliveryGUID || envelope.DedupeKey != contracts.GithubCICopyDedupeKey(reference.DeliveryGUID) {
		return msg, false, nil
	}
	repo, named, err := ciFrameRepository([]byte(envelope.Payload))
	if err != nil || !named || !strings.EqualFold(repo, reference.Repository.FullName) {
		return msg, false, nil
	}
	envelope.Topic = msg.Subject
	msg.Data, err = json.Marshal(envelope)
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

// firstUnresolvedCopy reports whether this is this process's first CI copy reference for sessionID
// that it could not resolve, and records it.
func (m *sessionRelays) firstUnresolvedCopy(sessionID string) bool {
	m.unresolvedMu.Lock()
	defer m.unresolvedMu.Unlock()
	if m.unresolved[sessionID] {
		return false
	}
	if m.unresolved == nil {
		m.unresolved = map[string]bool{}
	}
	m.unresolved[sessionID] = true
	return true
}
