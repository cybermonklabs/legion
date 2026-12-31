package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

func (s *Server) ResolveDeliveryTarget(ctx context.Context, route model.Route, delivery string) DeliveryTarget {
	if s.Deps.Envoy == nil {
		return DeliveryTarget{resolveError: listenerNotConfiguredText}
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.Deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return unheldRoleTarget(route.ID, err)
		}
	} else {
		target, err = s.Deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return DeliveryTarget{resolveError: deliveryErrorText(err)}
	}
	if target.State == dispatchenvoy.StateGone {
		return DeliveryTarget{
			sessionID: target.SessionID, title: target.Title, resolveError: contracts.NoLiveSession + " " + target.SessionID,
		}
	}
	if !apiaccess.AdvertisesDelivery(target, delivery) {
		return DeliveryTarget{sessionID: target.SessionID, title: target.Title,
			resolveError: modeRefusalText(target.SessionID, target.Title, delivery)}
	}
	return DeliveryTarget{sessionID: target.SessionID, title: target.Title}
}

func modeRefusalText(sessionID, title, delivery string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", sessionID, title, delivery)
}

type DeliveryTarget struct {
	sessionID, title, resolveError string
	redirect                       *handoffRedirect[DeliveryTarget]
	unheldRole                     string
}

type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

func unknownSessionTarget(sessionID string, err error) DeliveryTarget {
	answer := DeliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return DeliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[DeliveryTarget]{listenerAnswer: answer}}
}

func unheldRoleTarget(roleToken string, err error) DeliveryTarget {
	answer := DeliveryTarget{resolveError: deliveryErrorText(err)}
	if !dispatchenvoy.RoleAnswers(err) {
		if _, _, _, ok := legionclaim.CutClaimToken(roleToken); ok {
			answer.unheldRole = roleToken
		}
		return answer
	}
	return DeliveryTarget{redirect: &handoffRedirect[DeliveryTarget]{keepForRole: roleToken, listenerAnswer: answer}}
}

const listenerNotConfiguredText = "envoy listener: ENVOY_URL is not configured"

const listenerUnreachablePrefix = "envoy listener: "

const listenerAnsweredPrefix = "envoy listener answered: "

const listenerAccountTokenPrefix = "envoy listener account token: "

func deliveryErrorText(err error) string {
	reason := strings.TrimPrefix(err.Error(), "envoy listener unavailable: ")
	switch {
	case errors.Is(err, dispatchenvoy.ErrAccountToken):
		return listenerAccountTokenPrefix + err.Error()
	case errors.Is(err, dispatchenvoy.ErrUnreachable):
		return listenerUnreachablePrefix + reason
	case errors.Is(err, dispatchenvoy.ErrUnavailable):
		return listenerAnsweredPrefix + reason
	}
	return err.Error()
}

const listenerTakeoverWindow = 12 * time.Second

func retryableDeliveryFailure(failure string) bool {
	switch {
	case failure == listenerNotConfiguredText:
		return false
	case failure == receiptTimeoutText,
		failure == storeUnconfirmedText,
		strings.HasPrefix(failure, listenerUnreachablePrefix),
		strings.HasPrefix(failure, listenerAccountTokenPrefix),
		strings.HasPrefix(failure, contracts.NoLiveSession):
		return true
	}
	return false
}

type AttemptClaim struct {
	attempt   int
	claimedAt time.Time
}

func deliveryOutcome(deliveryError string, queued bool) (string, *string) {
	switch {
	case deliveryError != "":
		return model.DeliveryStateFailed, &deliveryError
	case queued:
		return model.DeliveryStateQueued, nil
	}
	return model.DeliveryStateSent, nil
}

func receiptError(failure *string) string {
	if failure == nil {
		return ""
	}
	return *failure
}

func settleDeliveryAttempt[T any](
	ctx context.Context,
	s *apiMoveCore.Server,
	reported T,
	settle func(context.Context, pgx.Tx) (T, error),
	answered func(context.Context, pgx.Tx) (row T, mine bool, replyID *string, err error),
	receiptOf func(T) model.Event,
	stated func(b *store.WriteBatch, attempt T) error,
) (T, error) {
	var zero T
	tx, err := (&Server{Server: s}).beginDeliverySettlement(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if err := s.Deps.Events.LockOwners(ctx, tx, receiptOf(reported)); err != nil {
		return zero, err
	}
	var attempt T
	wrote := false
	if settle != nil {
		attempt, err = settle(ctx, tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, err
		}
		wrote = err == nil
	}
	if !wrote {
		settled, mine, replyID, err := answered(ctx, tx)
		if err != nil {
			return zero, err
		}
		if !mine || replyID == nil {
			if err := tx.Commit(ctx); err != nil {
				return zero, err
			}
			return settled, nil
		}
		attempt = settled
	}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.Deps.Events.QueueAppend(b, receiptOf(attempt), func(written model.Event) { event = written }); err != nil {
			return err
		}
		if stated == nil || !wrote {
			return nil
		}
		return stated(b, attempt)
	}); err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	s.Publish(ctx, event)
	return attempt, nil
}
