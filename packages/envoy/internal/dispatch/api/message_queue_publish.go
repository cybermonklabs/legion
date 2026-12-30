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
	wanted contracts.ExpectsReply, failure string, beforePublish func(context.Context) error, controllerDelivery string,
) (sendOutcome, error) {
	frame, err := s.sessionAudienceFrame(ctx, pending.frame, "")
	if err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	envelope := queuedEnvelope(listenerSendInput(
		pending.resolved.attemptSessionID, pending.resolved.Delivery, message.Body, key,
		pending.urgency, wanted, frame, false, controllerDelivery,
	))
	if err := envelope.Validate(); err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	if beforePublish != nil {
		if err := beforePublish(ctx); err != nil {
			return sendOutcome{beforeSendErr: err}, nil
		}
	}
	recipient := pending.resolved.attemptSessionID
	automatic := controllerDelivery == contracts.ControllerDeliverySearch || controllerDelivery == contracts.ControllerDeliveryRoutine
	guarded := automatic && s.Deps.ControllerDeliveryGate
	if automatic && !guarded {
		return sendOutcome{beforeSendErr: fmt.Errorf("%w: controller delivery authority is unavailable for %s Dispatch event %q to %q",
			errAutomaticDeliveryQueueRetry, envelope.ControllerDelivery, envelope.EventID, envelope.Topic)}, nil
	}
	duplicate, err := s.publishQueuedMessage(ctx, envelope, recipient, guarded)
	switch {
	case errors.Is(err, errQueuedPublishNotStartedAtExit):
		return sendOutcome{}, err
	case errors.Is(err, errQueuedPublishWaitAtExit):
		return sendOutcome{sendMade: true}, err
	case guarded && errors.Is(err, bus.ErrUnacknowledged):
		return sendOutcome{failure: storeUnconfirmedText, queueUnanswered: true, sendMade: true}, nil
	case guarded && controllerDelivery == contracts.ControllerDeliverySearch && errors.Is(err, bus.ErrAutomaticDeliveryIneligible):
		return sendOutcome{beforeSendErr: errSearchIntakeController}, nil
	case guarded && err != nil && !errors.Is(err, bus.ErrRefused):
		return sendOutcome{beforeSendErr: fmt.Errorf("%w: %w", errAutomaticDeliveryQueueRetry, err)}, nil
	case err != nil:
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
	errAutomaticDeliveryQueueRetry   = errors.New("Dispatch must retry queuing the automatic delivery")
)

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

func (s *server) publishQueuedMessage(ctx context.Context, envelope contracts.Envelope, recipient string, guardedAutomatic bool) (bool, error) {
	if !contracts.IsDispatchDeliveryClass(envelope.ControllerDelivery) {
		return false, bus.ControllerDeliveryClassError(envelope.Topic, envelope)
	}
	exit := s.NatsExit.Ctx
	publisher := s.Deps.AgentPublisher
	if exit.Err() != nil {
		return false, errQueuedPublishNotStartedAtExit
	}
	publishing, cancel := context.WithCancel(ctx)
	var admitted atomic.Bool
	duplicate, answered, err := bus.Bounded(exit, nil, func() (bool, error) {
		if exit.Err() != nil || !admitted.CompareAndSwap(false, true) || exit.Err() != nil {
			return false, errQueuedPublishNotStartedAtExit
		}
		if guardedAutomatic {
			guarded, ok := publisher.(interface {
				PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error)
			})
			if !ok {
				return false, errors.New("the queued message publisher cannot guard automatic delivery")
			}
			if owner, alias := contracts.TaskSubagentOwner(recipient); alias {
				recipient = owner
			}
			ack, err := guarded.PublishAutomaticEnvelope(publishing, recipient, envelope.Topic, envelope, bus.StoredMsgID(envelope), bus.Keep{})
			return ack.Duplicate, err
		}
		return publisher.PublishReportingDuplicateWithin(publishing, envelope)
	})
	cancel()
	if answered {
		return duplicate, err
	}
	if admitted.CompareAndSwap(false, true) {
		return false, errQueuedPublishNotStartedAtExit
	}
	slog.Warn(queuedPublishExitWarning, "topic", envelope.Topic, "event_id", envelope.EventID, "error", errQueuedPublishWaitAtExit)
	return false, errQueuedPublishWaitAtExit
}

func queueFailure(failure string, err error) string {
	return failure + "; Dispatch could not queue it for the session: " + err.Error()
}

func queuedEnvelope(input dispatchenvoy.SendInput) contracts.Envelope {
	envelope := contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
	envelope.ControllerDelivery = input.ControllerDelivery
	return envelope
}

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
	core.WriteJSON(w, http.StatusOK, queuedMessages{Queued: queued})
}
