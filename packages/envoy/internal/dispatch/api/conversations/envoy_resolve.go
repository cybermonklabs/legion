package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) ResolveDeliveryTarget(ctx context.Context, route model.Route, delivery string) DeliveryTarget {
	if s.Deps.Envoy == nil {
		return DeliveryTarget{resolveError: withoutEnvoyText}
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.Deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return DeliveryTarget{resolveError: deliveryErrorText(err), nobodyHolds: true}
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
	found := DeliveryTarget{sessionID: target.SessionID, title: target.Title, holderEpoch: target.HolderEpoch}
	switch {
	case target.State == dispatchenvoy.StateGone:
		found.resolveError = contracts.NoLiveSession + " " + target.SessionID
	case !apiaccess.AdvertisesDelivery(target, delivery):
		found.resolveError = modeRefusalText(target.SessionID, target.Title, delivery)
	}
	return found
}

func modeRefusalText(sessionID, title, delivery string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", sessionID, title, delivery)
}

type DeliveryTarget struct {
	sessionID, title, resolveError string
	holderEpoch                    uint64
	redirect                       *handoffRedirect[DeliveryTarget]
	nobodyHolds                    bool
}

type handoffRedirect[A any] struct {
	listenerAnswer A
}

func unknownSessionTarget(sessionID string, err error) DeliveryTarget {
	answer := DeliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return DeliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[DeliveryTarget]{listenerAnswer: answer}}
}

func unheldRoleText(role string) string { return "no holder for role " + role }

const withoutEnvoyText = "envoy: " + core.WithoutEnvoyText

const listenerUnreachablePrefix = "envoy listener: "

const listenerAnsweredPrefix = "envoy listener answered: "

func deliveryErrorText(err error) string {
	reason := strings.TrimPrefix(err.Error(), dispatchenvoy.ErrUnavailable.Error()+": ")
	switch {
	case errors.Is(err, dispatchenvoy.ErrUnreachable):
		return listenerUnreachablePrefix + reason
	case errors.Is(err, dispatchenvoy.ErrUnavailable):
		return listenerAnsweredPrefix + reason
	}
	return err.Error()
}

const listenerTakeoverWindow = 12 * time.Second

func retryableDeliveryFailure(failure string) bool {
	return failure == receiptTimeoutText ||
		failure == storeUnconfirmedText ||
		strings.HasPrefix(failure, listenerUnreachablePrefix) ||
		strings.HasPrefix(failure, contracts.NoLiveSession)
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
