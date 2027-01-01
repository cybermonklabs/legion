//go:build testhooks

package conversations

import (
	"context"
	"net/http"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type AgentPublishRecorder struct {
	mu     sync.Mutex
	copies []recordedCopy
}

type recordedCopy struct {
	subject, msgID string
	envelope       contracts.Envelope
}

func (r *AgentPublishRecorder) PublishSessionCopy(ctx context.Context, subject string, envelope contracts.Envelope, msgID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stored := range r.copies {
		if stored.msgID == msgID {
			return true, nil
		}
	}
	r.copies = append(r.copies, recordedCopy{subject: subject, msgID: msgID, envelope: envelope})
	return false, nil
}

func (r *AgentPublishRecorder) Published() []contracts.Envelope {
	stored := r.stored()
	envelopes := make([]contracts.Envelope, len(stored))
	for index, stored := range stored {
		envelopes[index] = stored.envelope
	}
	return envelopes
}

func (r *AgentPublishRecorder) stored() []recordedCopy {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.copies)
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
	Urgency        string `json:"urgency,omitempty" closedset:"urgency"`
}

func (s *Server) listQueuedMessages(w http.ResponseWriter, r *http.Request) {
	recorder, ok := s.Deps.AgentPublisher.(*AgentPublishRecorder)
	if !ok {
		core.WriteError(w, r, apicode.QueuedOnBus,
			"this process queues targeted messages on the bus, not in a test hook's recorder")
		return
	}
	stored := recorder.stored()
	queued := make([]queuedMessage, len(stored))
	for index, stored := range stored {
		envelope := stored.envelope
		queued[index] = queuedMessage{
			Subject:        stored.subject,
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

func NewAgentPublishRecorder() *AgentPublishRecorder {
	return &AgentPublishRecorder{}
}
