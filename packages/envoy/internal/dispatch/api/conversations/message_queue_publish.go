package conversations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

func (s *Server) mayQueueForUnknownSessionOf(target, attemptSessionID string, connectedOnly bool, failure string) bool {
	if s.Deps.AgentPublisher == nil || connectedOnly || !strings.HasPrefix(failure, contracts.NoLiveSession) {
		return false
	}
	route, err := model.ParseRoute(target)
	return err == nil && route.Kind == "session" && route.ID == attemptSessionID
}

type QueuedSend struct {
	project, sessionID, delivery, body string
	urgency                            *string
	frame                              []byte
	anyPrivate                         bool
	protected                          access.ProtectedProjects
	// post, route and attempt name the delivery, so that a queued send reaches no unkeyed writer for
	// a protected delivery.
	post    listenerwire.DispatchPost
	route   string
	attempt int
}

func (s *Server) QueueForUnknownSession(
	ctx context.Context, send QueuedSend, key string, wanted contracts.ExpectsReply, failure string, limit time.Time,
) (SendOutcome, error) {
	protected, err := s.settleUnkeyedDelivery(ctx, resolvedDelivery{
		route: send.route, post: send.post, attempt: send.attempt, idempotencyKey: key,
	})
	if err != nil {
		return SendOutcome{failure: queueFailure(failure, err)}, nil
	}
	if protected {
		return SendOutcome{failure: unkeyedWriterText}, nil
	}
	frame, err := s.agentFrame(ctx, send.frame, "", send.project, send.anyPrivate, send.protected.For(send.sessionID))
	if err != nil {
		return SendOutcome{failure: queueFailure(failure, err)}, nil
	}
	envelope := queuedEnvelope(listenerSendInput(send.sessionID, send.delivery, send.body, key, send.urgency, wanted, frame, false))
	if err := envelope.Validate(); err != nil {
		return SendOutcome{failure: queueFailure(failure, err)}, nil
	}
	msgID := bus.StoredMsgID(envelope)
	placed, err := s.Deps.SessionCopyForm.Place(send.project, send.sessionID)
	if err != nil {
		slog.Warn("dispatch: a queued message stays on the session's agent subject, since Dispatch's form cannot name it",
			"event_id", envelope.EventID, "subject", placed.Subject, "error", err)
	}
	envelope.Topic = placed.Topic
	sentAt := time.Now()
	duplicate, err := s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID)
	if errors.Is(err, bus.ErrTooLarge) {
		now, clockErr := s.relayNow(ctx)
		if clockErr != nil {
			return SendOutcome{sendMade: true}, clockErr
		}
		if !now.Before(limit) {
			return SendOutcome{failure: queueFailure(failure, err), sendMade: true}, nil
		}
		slog.Warn("dispatch: a queued message was refused for its size, so it goes out again with the payload left out",
			"subject", placed.Subject, "event_id", envelope.EventID, "error", err)
		envelope.Payload = model.StandInFrame(envelope.Payload)
		sentAt = time.Now()
		duplicate, err = s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID)
	}
	roundTrip := time.Since(sentAt)
	if err != nil {
		if errors.Is(err, errQueuedPublishNotStartedAtExit) {
			return SendOutcome{}, err
		}
		if errors.Is(err, errQueuedPublishWaitAtExit) {
			return SendOutcome{sendMade: true}, err
		}
		return SendOutcome{failure: queueFailure(failure, err), queueUnanswered: bus.PublishUnanswered(err), sendMade: true}, nil
	}
	if duplicate {
		return SendOutcome{duplicate: true, queued: true, destination: "session", sendMade: true, roundTrip: roundTrip}, nil
	}
	return SendOutcome{envelopeID: &envelope.EventID, queued: true, destination: "session", sendMade: true, roundTrip: roundTrip}, nil
}

var (
	errQueuedPublishNotStartedAtExit = errors.New("the exit deadline passed before Dispatch tried to queue the message")
	errQueuedPublishWaitAtExit       = fmt.Errorf("Dispatch stopped waiting for NATS at the exit deadline: %w", bus.ErrUnacknowledged)
)

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

func (s *Server) publishQueuedMessage(ctx context.Context, subject string, envelope contracts.Envelope, msgID string) (bool, error) {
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
