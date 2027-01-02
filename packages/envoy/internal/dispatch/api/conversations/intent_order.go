package conversations

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These helpers came from relay_message_intent.go, which main #11493 removed with the message relay path;
// the comment relay (relay_comment_intent.go) and the shared relay (relay_intent.go) still use them.

var unorderedDeliberateIntentSQL = `select exists (
	select 1 from delivery_intents d where d.id = $1 and ` +
	model.EarlierPendingIntentSQL("d", `not (earlier.id::text = any(coalesce($2::text[], '{}')))`) + `
)`

func checkDeliberateIntentOrder(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent) error {
	if !intent.ControllerDeliveryRead || intent.ControllerDelivery != contracts.ControllerDeliveryDeliberate || intent.GivesUp() {
		return nil
	}
	var pending bool
	if err := tx.QueryRow(ctx, unorderedDeliberateIntentSQL, intent.ID, intent.OrderTurn.EarlierIntentIDs()).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return model.ErrEarlierDeliberateIntent
	}
	return nil
}

func refusedClasslessSend(intent model.DeliveryIntent, pinnedSession string) bool {
	if pinnedSession == "" || intent.FirstTriedAt == nil || intent.AttemptCount != 1 {
		return false
	}
	const refused = listenerUnreachablePrefix + `listener returned 503: controller delivery classification "" refused from source "dispatch" session "" event "`
	reason, ok := strings.CutPrefix(intent.LastRetryFailure(), refused)
	if !ok {
		return false
	}
	event, target, ok := strings.Cut(reason, `" to `)
	return ok && event != "" && target == fmt.Sprintf("%q", contracts.LegacyAgentSubject(pinnedSession))
}

func classifyIntentDelivery(intent model.DeliveryIntent, actor model.Actor, claim AttemptClaim) (string, *RelaySettle) {
	if class := model.ClassifyIntentDelivery(intent, actor); class != "" {
		return class, nil
	}
	failure := fmt.Sprintf("Dispatch %s %s attempt %d cannot classify delivery reason %q from actor kind %q",
		intent.PostKind, intent.PostID, intent.Attempt, intent.Reason, actor.Kind)
	return "", &RelaySettle{
		claim: claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true,
	}
}
