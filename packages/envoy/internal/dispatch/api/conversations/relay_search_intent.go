package conversations

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	errSearchIntakeClaimsUnread = errors.New("Dispatch could not read controller claims for this search intake message")
	errSearchIntakeController   = errors.New("Dispatch does not send automatic search intake messages to a controller")
)

func (s *Server) searchIntakePrecheck(
	ctx context.Context, intent model.DeliveryIntent, send resolvedDelivery, attempt RelayedAttempt, claim AttemptClaim, fence model.Fence,
) (model.IntentOutcome, bool, error) {
	if intent.Reason != model.IntentReasonSearchIntake {
		return model.IntentOutcome{}, false, nil
	}
	err := s.checkSearchIntakeRecipient(ctx, intent.Target, core.Deref(send.target.SessionID))
	if err == nil {
		return model.IntentOutcome{}, false, nil
	}
	if errors.Is(err, errSearchIntakeController) {
		outcome, err := s.settleSearchIntakeRefusal(ctx, intent, attempt, claim, fence)
		return outcome, true, err
	}
	outcome, err := s.recordIntentRetry(ctx, intent, attempt, SendOutcome{failure: err.Error()}, fence)
	return outcome, true, err
}

func (s *Server) settleSearchIntakeRefusal(
	ctx context.Context, intent model.DeliveryIntent, attempt RelayedAttempt, claim AttemptClaim, fence model.Fence,
) (model.IntentOutcome, error) {
	state, failure := model.IntentRefused, errSearchIntakeController.Error()
	if previous := unconfirmedSearchDelivery(intent); previous != "" {
		state, failure = model.IntentFailed, previous
	}
	return s.SettleRelayIntent(ctx, intent, attempt, RelaySettle{
		claim: claim, intentState: state, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true,
	}, fence)
}

func unconfirmedSearchDelivery(intent model.DeliveryIntent) string {
	if intent.Reason != model.IntentReasonSearchIntake {
		return ""
	}
	switch failure := intent.LastRetryFailure(); failure {
	case storeUnconfirmedText, receiptTimeoutText:
		return failure
	default:
		return ""
	}
}

func (s *Server) checkSearchIntakeRecipient(ctx context.Context, requested, resolved string) error {
	if s.Deps.ControllerHolders == nil {
		return errSearchIntakeClaimsUnread
	}
	holders, err := s.Deps.ControllerHolders(ctx)
	if err != nil {
		return errSearchIntakeClaimsUnread
	}
	_, requestedIsController := holders[strings.TrimPrefix(requested, "session:")]
	_, resolvedIsController := holders[resolved]
	if requestedIsController || resolvedIsController {
		return errSearchIntakeController
	}
	return nil
}
