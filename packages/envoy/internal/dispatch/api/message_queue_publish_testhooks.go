//go:build testhooks

package api

import (
	"context"
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type AgentPublishRecorder struct {
	mu        sync.Mutex
	envelopes []contracts.Envelope
}

func NewAgentPublishRecorder() *AgentPublishRecorder {
	return &AgentPublishRecorder{}
}

func (r *AgentPublishRecorder) PublishReportingDuplicateWithin(ctx context.Context, envelope contracts.Envelope) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stored := range r.envelopes {
		if stored.Topic == envelope.Topic && stored.DedupeKey == envelope.DedupeKey {
			return true, nil
		}
	}
	r.envelopes = append(r.envelopes, envelope)
	return false, nil
}

func (r *AgentPublishRecorder) Published() []contracts.Envelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.envelopes)
}

type queuedMessages struct {
	Queued []queuedMessage `json:"queued"`
}

type queuedMessage struct {
	Subject        string `json:"subject"`
	DedupeKey      string `json:"dedupe_key"`
	EventID        string `json:"event_id"`
	Source         string `json:"source"`
	PayloadSummary string `json:"payload_summary"`
	Payload        string `json:"payload"`
	Urgency        string `json:"urgency,omitempty"`
}

func (s *server) listQueuedMessages(w http.ResponseWriter, r *http.Request) {
	recorder, ok := s.Deps.AgentPublisher.(*AgentPublishRecorder)
	if !ok {
		core.WriteError(w, r, apicode.QueuedOnBus,
			"this process queues targeted messages on the bus, not in a test hook's recorder")
		return
	}
	stored := recorder.Published()
	queued := make([]queuedMessage, len(stored))
	for index, envelope := range stored {
		queued[index] = queuedMessage{
			Subject:        envelope.Topic,
			DedupeKey:      envelope.DedupeKey,
			EventID:        envelope.EventID,
			Source:         envelope.Source,
			PayloadSummary: envelope.PayloadSummary,
			Payload:        envelope.Payload,
			Urgency:        envelope.Urgency,
		}
	}
	routing.WriteJSON(w, http.StatusOK, queuedMessages{Queued: queued})
}
