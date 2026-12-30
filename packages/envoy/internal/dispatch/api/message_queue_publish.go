package api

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
	msgID := bus.StoredMsgID(envelope)
	placed, err := s.Deps.SessionCopyForm.Place(
		pending.project, pending.resolved.attemptSessionID, s.takesSessionCopyForm(ctx, pending.project))
	if err != nil {
		slog.Warn("dispatch: a queued message stays on the session's agent subject, since Dispatch's form cannot name it",
			"event_id", envelope.EventID, "subject", placed.Subject, "error", err)
	}
	envelope.Topic = placed.Topic
	sentAt := time.Now()
	duplicate, err := s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID)
	if errors.Is(err, bus.ErrTooLarge) {
		slog.Warn("dispatch: a queued message was refused for its size, so it goes out again with the payload left out",
			"subject", placed.Subject, "event_id", envelope.EventID, "error", err)
		envelope.Payload = model.StandInFrame(envelope.Payload)
		sentAt = time.Now()
		duplicate, err = s.publishQueuedMessage(ctx, placed.Subject, envelope, msgID)
	}
	roundTrip := time.Since(sentAt)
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
		return sendOutcome{duplicate: true, queued: true, destination: "session", sendMade: true, roundTrip: roundTrip}, nil
	}
	return sendOutcome{envelopeID: &envelope.EventID, queued: true, destination: "session", sendMade: true, roundTrip: roundTrip}, nil
}

var (
	errQueuedPublishNotStartedAtExit = errors.New("the exit deadline passed before Dispatch tried to queue the message")
	errQueuedPublishWaitAtExit       = fmt.Errorf("Dispatch stopped waiting for NATS at the exit deadline: %w", bus.ErrUnacknowledged)
)

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

// takesSessionCopyForm reports whether a post's copy about project may go on Dispatch's own form for
// its session: with the form on, where the project is public and never had a switch. A send carries the
// post's text of this moment, which an edit may have written in private after the post's own event, so
// that event's state at its write does not settle it.
func (s *server) takesSessionCopyForm(ctx context.Context, project string) bool {
	if !s.Deps.SessionCopyForm || project == "" {
		return false
	}
	projects, err := access.ReadPrivacy(ctx, s.Deps.Store.Pool, map[string]int64{project: 0})
	return err == nil && projects[project].PublicFor(nil)
}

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
