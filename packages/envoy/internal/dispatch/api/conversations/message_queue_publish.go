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
}

func (s *Server) QueueForUnknownSession(
<<<<<<< HEAD
	ctx context.Context, message model.Message, pending PendingMessageDelivery, key string,
	wanted contracts.ExpectsReply, failure string, limit time.Time, beforePublish func(context.Context) error, controllerDelivery string,
=======
	ctx context.Context, send QueuedSend, key string, wanted contracts.ExpectsReply, failure string, limit time.Time,
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
) (SendOutcome, error) {
	frame, err := s.agentFrame(ctx, send.frame, "", send.project, send.anyPrivate, send.protected.For(send.sessionID))
	if err != nil {
		return SendOutcome{failure: queueFailure(failure, err)}, nil
	}
<<<<<<< HEAD
	envelope := queuedEnvelope(listenerSendInput(
		session, pending.resolved.Delivery, message.Body, key,
		pending.urgency, wanted, frame, false, controllerDelivery,
	))
=======
	envelope := queuedEnvelope(listenerSendInput(send.sessionID, send.delivery, send.body, key, send.urgency, wanted, frame, false))
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
	if beforePublish != nil {
		if err := beforePublish(ctx); err != nil {
			return SendOutcome{beforeSendErr: err}, nil
		}
	}
	automatic := controllerDelivery == contracts.ControllerDeliverySearch || controllerDelivery == contracts.ControllerDeliveryRoutine
	guarded := automatic && s.Deps.ControllerDeliveryGate
	if automatic && !guarded {
		return SendOutcome{beforeSendErr: fmt.Errorf("%w: controller delivery authority is unavailable for %s Dispatch event %q to %q",
			errAutomaticDeliveryQueueRetry, envelope.ControllerDelivery, envelope.EventID, envelope.Topic)}, nil
	}
	sentAt := time.Now()
	duplicate, err := s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID, session, guarded)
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
		duplicate, err = s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID, session, guarded)
	}
	roundTrip := time.Since(sentAt)
	switch {
	case errors.Is(err, errQueuedPublishNotStartedAtExit):
		return SendOutcome{}, err
	case errors.Is(err, errQueuedPublishWaitAtExit):
		return SendOutcome{sendMade: true}, err
	case guarded && errors.Is(err, bus.ErrUnacknowledged):
		return SendOutcome{failure: storeUnconfirmedText, queueUnanswered: true, sendMade: true}, nil
	case guarded && controllerDelivery == contracts.ControllerDeliverySearch && errors.Is(err, bus.ErrAutomaticDeliveryIneligible):
		return SendOutcome{beforeSendErr: errSearchIntakeController}, nil
	case guarded && err != nil && !errors.Is(err, bus.ErrRefused):
		return SendOutcome{beforeSendErr: fmt.Errorf("%w: %w", errAutomaticDeliveryQueueRetry, err)}, nil
	case err != nil:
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
	errAutomaticDeliveryQueueRetry   = errors.New("Dispatch must retry queuing the automatic delivery")
)

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

func (s *Server) publishQueuedMessage(ctx context.Context, subject string, envelope contracts.Envelope, msgID, recipient string, guardedAutomatic bool) (bool, error) {
	if !contracts.IsDispatchDeliveryClass(envelope.ControllerDelivery) {
		return false, bus.ControllerDeliveryClassError(subject, envelope)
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
			ack, err := guarded.PublishAutomaticEnvelope(publishing, recipient, subject, envelope, msgID, bus.Keep{})
			return ack.Duplicate, err
		}
		return publisher.PublishSessionCopy(publishing, subject, envelope, msgID)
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
	envelope := contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
	envelope.ControllerDelivery = input.ControllerDelivery
	return envelope
}
