//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) mayQueueForUnknownSession(
	message model.Message, pending pendingMessageDelivery, connectedOnly bool, failure string,
) bool {
	if s.Deps.AgentPublisher == nil || connectedOnly || !strings.HasPrefix(failure, contracts.NoLiveSession) {
		return false
	}
	route, err := model.ParseRoute(core.MessageTarget(message.Target))
	return err == nil && route.Kind == "session" && route.ID == pending.resolved.attemptSessionID
}

func (s *server) queueForUnknownSession(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, key string,
	wanted contracts.ExpectsReply, failure string, limit time.Time,
) (sendOutcome, error) {
	frame, err := s.sessionAudienceFrame(ctx, pending.frame, "")
	if err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	envelope := queuedEnvelope(listenerSendInput(
		pending.resolved.attemptSessionID, pending.resolved.Delivery, message.Body, key,
		pending.urgency, wanted, frame, false,
	))
	if err := envelope.Validate(); err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	msgID := bus.StoredMsgID(envelope)
	placed, err := s.Deps.SessionCopyForm.Place(pending.project, pending.resolved.attemptSessionID)
	if err != nil {
		slog.Warn("dispatch: a queued message stays on the session's agent subject, since Dispatch's form cannot name it",
			"event_id", envelope.EventID, "subject", placed.Subject, "error", err)
	}
	envelope.Topic = placed.Topic
	duplicate, err := s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID)
	if errors.Is(err, bus.ErrTooLarge) {
		now, clockErr := s.relayNow(ctx)
		if clockErr != nil {
			return sendOutcome{sendMade: true}, clockErr
		}
		if !now.Before(limit) {
			return sendOutcome{failure: queueFailure(failure, err), sendMade: true}, nil
		}
		slog.Warn("dispatch: a queued message was refused for its size, so it goes out again with the payload left out",
			"subject", placed.Subject, "event_id", envelope.EventID, "error", err)
		envelope.Payload = model.StandInFrame(envelope.Payload)
		duplicate, err = s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID)
	}
	if err != nil {
		if errors.Is(err, errQueuedPublishNotStartedAtExit) {
			return sendOutcome{}, err
		}
		if errors.Is(err, errQueuedPublishWaitAtExit) {
			return sendOutcome{sendMade: true}, err
		}
		return sendOutcome{failure: queueFailure(failure, err), queueUnanswered: bus.PublishUnanswered(err), sendMade: true}, nil
	}
	if duplicate {
		return sendOutcome{duplicate: true, queued: true, destination: "session", sendMade: true}, nil
	}
	return sendOutcome{envelopeID: &envelope.EventID, queued: true, destination: "session", sendMade: true}, nil
}

var (
	errQueuedPublishNotStartedAtExit = errors.New("the exit deadline passed before Dispatch tried to queue the message")
	errQueuedPublishWaitAtExit       = fmt.Errorf("Dispatch stopped waiting for NATS at the exit deadline: %w", bus.ErrUnacknowledged)
)

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

func (s *server) publishQueuedMessage(ctx context.Context, subject string, envelope contracts.Envelope, msgID string) (bool, error) {
	exit := s.NatsExit.Ctx
	publish := s.Deps.AgentPublisher.PublishSessionCopy
	if exit.Err() != nil {
		return false, errQueuedPublishNotStartedAtExit
	}
	publishing, cancel := context.WithCancel(ctx)
	var admitted atomic.Bool
	duplicate, answered, err := bus.Bounded(exit, nil, func() (bool, error) {
		if exit.Err() != nil || !admitted.CompareAndSwap(false, true) || exit.Err() != nil {
			return false, errQueuedPublishNotStartedAtExit
		}
		return publish(publishing, subject, envelope, msgID)
	})
	cancel()
	if answered {
		return duplicate, err
	}
	if admitted.CompareAndSwap(false, true) {
		return false, errQueuedPublishNotStartedAtExit
	}
	slog.Warn(queuedPublishExitWarning, "subject", subject, "event_id", envelope.EventID, "error", errQueuedPublishWaitAtExit)
	return false, errQueuedPublishWaitAtExit
}

func queueFailure(failure string, err error) string {
	return failure + "; Dispatch could not queue it for the session: " + err.Error()
}

func queuedEnvelope(input dispatchenvoy.SendInput) contracts.Envelope {
	return contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
}

type AgentPublishRecorder struct {
	mu     sync.Mutex
	copies []recordedCopy
}

type recordedCopy struct {
	subject, msgID string
	envelope       contracts.Envelope
}

func NewAgentPublishRecorder() *AgentPublishRecorder {
	return &AgentPublishRecorder{}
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
	Urgency        string `json:"urgency,omitempty"`
}

func (s *server) listQueuedMessages(w http.ResponseWriter, r *http.Request) {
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
	core.WriteJSON(w, http.StatusOK, queuedMessages{Queued: queued})
}
