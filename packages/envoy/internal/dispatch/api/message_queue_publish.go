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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AgentPublisher is what a person's targeted message is queued through when no store of the
// listener's holds its session (queueForUnknownSession, message_queue_publish.go): the bus client
// (*bus.Client) where the deployment has NATS, and an AgentPublishRecorder in a test process that
// has none.
type AgentPublisher interface {
	PublishAckWithin(context.Context, contracts.Envelope) (bus.StoredAck, error)
}

func (s *server) mayQueueForUnknownSession(
	message model.Message, pending pendingMessageDelivery, connectedOnly bool, failure string,
) bool {
	if s.deps.AgentPublisher == nil || connectedOnly || !strings.HasPrefix(failure, contracts.NoLiveSession) {
		return false
	}
	route, err := model.ParseRoute(messageTarget(message.Target))
	return err == nil && route.Kind == "session" && route.ID == pending.resolved.attemptSessionID
}

func (s *server) queueForUnknownSession(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, key string,
	wanted contracts.ExpectsReply, failure string,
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
	ack, err := s.publishQueuedMessage(ctx, envelope)
	if err != nil {
		if errors.Is(err, errQueuedPublishNotStartedAtExit) || errors.Is(err, errQueuedPublishWaitAtExit) {
			return sendOutcome{}, err
		}
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	if ack.Duplicate {
		return sendOutcome{duplicate: true, queued: true, destination: "session", deliveredAt: ack.At}, nil
	}
	return sendOutcome{envelopeID: &envelope.EventID, queued: true, destination: "session", deliveredAt: ack.At}, nil
}

var (
	errQueuedPublishNotStartedAtExit = errors.New("the exit deadline passed before Dispatch tried to queue the message")
	errQueuedPublishWaitAtExit       = fmt.Errorf("Dispatch stopped waiting for NATS at the exit deadline: %w", bus.ErrUnacknowledged)
)

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

func (s *server) publishQueuedMessage(ctx context.Context, envelope contracts.Envelope) (bus.StoredAck, error) {
	exit := s.natsExit.ctx
	publish := s.deps.AgentPublisher.PublishAckWithin
	if exit.Err() != nil {
		return bus.StoredAck{}, errQueuedPublishNotStartedAtExit
	}
	publishing, cancel := context.WithCancel(ctx)
	var admitted atomic.Bool
	ack, answered, err := bus.Bounded(exit, nil, func() (bus.StoredAck, error) {
		if exit.Err() != nil || !admitted.CompareAndSwap(false, true) || exit.Err() != nil {
			return bus.StoredAck{}, errQueuedPublishNotStartedAtExit
		}
		return publish(publishing, envelope)
	})
	cancel()
	if answered {
		return ack, err
	}
	if admitted.CompareAndSwap(false, true) {
		return bus.StoredAck{}, errQueuedPublishNotStartedAtExit
	}
	slog.Warn(queuedPublishExitWarning, "topic", envelope.Topic, "event_id", envelope.EventID, "error", errQueuedPublishWaitAtExit)
	return bus.StoredAck{}, errQueuedPublishWaitAtExit
}

func queueFailure(failure string, err error) string {
	return failure + "; Dispatch could not queue it for the session: " + err.Error()
}

func queuedEnvelope(input dispatchenvoy.SendInput) contracts.Envelope {
	return contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
}

type AgentPublishRecorder struct {
	mu        sync.Mutex
	envelopes []contracts.Envelope
}

func NewAgentPublishRecorder() *AgentPublishRecorder {
	return &AgentPublishRecorder{}
}

func (r *AgentPublishRecorder) PublishAckWithin(ctx context.Context, envelope contracts.Envelope) (bus.StoredAck, error) {
	if err := ctx.Err(); err != nil {
		return bus.StoredAck{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stored := range r.envelopes {
		if stored.Topic == envelope.Topic && stored.DedupeKey == envelope.DedupeKey {
			return bus.StoredAck{Duplicate: true, At: time.Now()}, nil
		}
	}
	r.envelopes = append(r.envelopes, envelope)
	return bus.StoredAck{At: time.Now()}, nil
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
	if !s.requireAuthenticated(w, r) {
		return
	}
	recorder, ok := s.deps.AgentPublisher.(*AgentPublishRecorder)
	if !ok {
		writeError(w, r, apicode.QueuedOnBus,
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
	WriteJSON(w, http.StatusOK, queuedMessages{Queued: queued})
}
